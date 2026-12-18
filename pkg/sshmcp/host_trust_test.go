package sshmcp

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cigar/sshmcp/internal/state"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func hostSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, secret, e := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, e)
	sign, e := ssh.NewSignerFromKey(secret)
	require.NoError(t, e)
	return sign
}

func trustStore(t *testing.T) *state.Store {
	t.Helper()
	db, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestHostKeyPolicy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SSHMCP_KNOWN_HOSTS", "")
	db := trustStore(t)
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}
	k, other := hostSigner(t).PublicKey(), hostSigner(t).PublicKey()
	auto := &AuthConfig{HostKeys: db}
	trust, e := verifier(auto)
	require.NoError(t, e)
	require.NoError(t, trust("Lab.Example.:22", addr, k))
	require.ErrorContains(t, trust("lab.example:22", addr, other), "HOST_KEY_MISMATCH")
	require.NoError(t, trust("lab.example:2222", addr, other))
	require.NoError(t, trust("[0:0:0:0:0:0:0:1]:22", addr, k))
	require.ErrorContains(t, trust("[::1]:22", addr, other), "HOST_KEY_MISMATCH")
	require.NoError(t, trust("lab.example:22", addr, k))
	strict, e := verifier(&AuthConfig{})
	require.NoError(t, e)
	require.ErrorContains(t, strict("lab.example:22", addr, k), "HOST_KEY_UNKNOWN")
	f := filepath.Join(home, "trust")
	auto.KnownHosts = f
	_, e = verifier(auto)
	require.ErrorContains(t, e, "HOST_KEY_UNAVAILABLE")
	require.NoError(t, os.WriteFile(f, []byte("not a key\n"), 0600))
	_, e = verifier(auto)
	require.ErrorContains(t, e, "HOST_KEY_UNAVAILABLE")
	line := "@revoked " + knownhosts.Line([]string{"*"}, k) + "\n"
	require.NoError(t, os.WriteFile(f, []byte(line), 0600))
	blocked, e := verifier(auto)
	require.NoError(t, e)
	require.ErrorContains(t, blocked("lab.example:22", addr, k), "HOST_KEY_REVOKED")
	require.NoError(t, db.Close())
	require.ErrorContains(t, trust("lab.example:22", addr, k), "HOST_KEY_STORE_FAILED")
}

func TestHostKeyConcurrentFirstUse(t *testing.T) {
	f := filepath.Join(t.TempDir(), "empty")
	require.NoError(t, os.WriteFile(f, nil, 0600))
	path := filepath.Join(t.TempDir(), "hosts.db")
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}
	keys := []ssh.PublicKey{hostSigner(t).PublicKey(), hostSigner(t).PublicKey()}
	const workers = 10
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]error, workers)
	for i := range workers {
		s, e := state.Open(path)
		require.NoError(t, e)
		defer s.Close()
		check, e := verifier(&AuthConfig{KnownHosts: f, HostKeys: s})
		require.NoError(t, e)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i] = check(addr.String(), addr, keys[i%2])
		}()
	}
	close(start)
	wg.Wait()
	for i, e := range results {
		if (i%2 == 0) == (results[0] == nil) {
			require.NoError(t, e)
		} else {
			require.ErrorContains(t, e, "HOST_KEY_MISMATCH")
		}
	}
}

// Offer an ECDSA key before the known Ed25519 key. Count actual password
// callbacks to verify negotiation cannot submit credentials to a wrong key.
func TestHostKeyNegotiateTrustedAlternative(t *testing.T) {
	trusted := hostSigner(t)
	secret, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, e)
	preferred, e := ssh.NewSignerFromKey(secret)
	require.NoError(t, e)
	l, e := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, e)
	address := l.Addr().String()
	port := l.Addr().(*net.TCPAddr).Port
	var attempts, auths atomic.Int32
	config := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, _ []byte) (*ssh.Permissions, error) { auths.Add(1); return nil, nil },
	}
	config.AddHostKey(preferred)
	config.AddHostKey(trusted)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			attempts.Add(1)
			_ = c.SetDeadline(time.Now().Add(4 * time.Second))
			sc, chs, reqs, e := ssh.NewServerConn(c, config)
			if e != nil {
				_ = c.Close()
				continue
			}
			go ssh.DiscardRequests(reqs)
			for ch := range chs {
				_ = ch.Reject(ssh.Prohibited, "test")
			}
			_ = sc.Close()
		}
	}()
	defer func() { _ = l.Close(); <-done }()
	f := filepath.Join(t.TempDir(), "known_hosts")
	stored := trustStore(t)
	good := trusted.PublicKey()
	fp := ssh.FingerprintSHA256(good)
	_, _, e = stored.BindHostKey(t.Context(), address, good.Type(), fp)
	require.NoError(t, e)
	for _, source := range []string{"file", "learned", "pin", "changed"} {
		t.Run(source, func(t *testing.T) {
			auth := &AuthConfig{KnownHosts: f, Type: AuthTypePassword, Password: "dummy"}
			var content string
			switch source {
			case "file":
				content = knownhosts.HashHostname(knownhosts.Normalize(address)) + " " + string(ssh.MarshalAuthorizedKey(good))
			case "learned":
				auth.HostKeys = stored
			case "pin":
				auth.HostPin = fp
			case "changed":
				auth.HostPin = ssh.FingerprintSHA256(hostSigner(t).PublicKey())
			}
			require.NoError(t, os.WriteFile(f, []byte(content), 0600))
			before := auths.Load()
			client, err := CreateSSHClient("127.0.0.1", port, "example", auth, 4*time.Second)
			if source == "changed" {
				require.ErrorContains(t, err, "HOST_KEY_MISMATCH")
				require.Equal(t, before, auths.Load())
			} else {
				require.NoError(t, err)
				_ = client.Close()
				require.Equal(t, before+1, auths.Load())
			}
		})
	}
	require.LessOrEqual(t, attempts.Load(), int32(10))
}
