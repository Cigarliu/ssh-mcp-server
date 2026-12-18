package sshmcp

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Only the standalone server supplies a durable store in accept-new mode.
// A missing store means strict verification, never ephemeral trust.
type HostKeyStore interface {
	HostKey(context.Context, string) (string, string, error)
	BindHostKey(context.Context, string, string, string) (string, string, error)
}

// HostKeyError is local to the transport. Do not forward it to model tools.
type HostKeyError struct {
	Code         string
	alternatives []string
}

func (e *HostKeyError) Error() string { return e.Code }

func hostEndpoint(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	if ip, e := netip.ParseAddr(host); e == nil {
		host = ip.Unmap().String()
	} else {
		host = strings.TrimSuffix(strings.ToLower(host), ".")
	}
	if host == "" || port == "" {
		return ""
	}
	return net.JoinHostPort(host, port)
}

// Select only other algorithms that can present a previously trusted key.
// An RSA public key may authenticate with either SHA-2 signature variant.
func keyAlgorithms(types []string, ignore map[string]bool) []string {
	var out []string
	for _, alg := range ssh.SupportedAlgorithms().HostKeys {
		if strings.Contains(alg, "-cert-") {
			continue
		}
		typ := alg
		if alg == ssh.KeyAlgoRSASHA256 || alg == ssh.KeyAlgoRSASHA512 {
			typ = ssh.KeyAlgoRSA
		}
		if !ignore[typ] && (types == nil || slices.Contains(types, typ)) {
			out = append(out, alg)
		}
	}
	return out
}

func verifier(ac *AuthConfig) (ssh.HostKeyCallback, error) {
	name := ac.KnownHosts
	if name == "" {
		name = os.Getenv("SSHMCP_KNOWN_HOSTS")
	}
	implicit := name == ""
	if implicit {
		name = "~/.ssh/known_hosts"
	}
	file := expandHome(name)
	check, err := knownhosts.New(file)
	if err != nil {
		// Only an absent default file is an empty trust set. A broken
		// symlink, parse error or inaccessible configured file is not.
		_, statErr := os.Lstat(file)
		if ac.HostPin == "" && !(implicit && errors.Is(err, os.ErrNotExist) && errors.Is(statErr, os.ErrNotExist)) {
			return nil, &HostKeyError{Code: "HOST_KEY_UNAVAILABLE"}
		}
		check = nil
	}
	// One verifier per connection. Alternate key negotiations can only
	// narrow the candidate set, never trust a mismatching key.
	seen := map[string]bool{}
	return func(addr string, remote net.Addr, k ssh.PublicKey) error {
		endpoint := hostEndpoint(addr)
		if endpoint == "" {
			return &HostKeyError{Code: "HOST_KEY_UNAVAILABLE"}
		}
		fingerprint := ssh.FingerprintSHA256(k)
		mismatch := func(types []string) error {
			seen[k.Type()] = true
			return &HostKeyError{Code: "HOST_KEY_MISMATCH", alternatives: keyAlgorithms(types, seen)}
		}
		var expected []string
		if check != nil {
			// Check the literal and canonical names. Preserve hashed entries,
			// wildcards, revocations and CA checks from x/crypto.
			for _, target := range []string{addr, endpoint} {
				e := check(target, remote, k)
				var revoked *knownhosts.RevokedError
				if errors.As(e, &revoked) {
					return &HostKeyError{Code: "HOST_KEY_REVOKED"}
				}
				if ac.HostPin != "" {
					break
				}
				if e == nil {
					return nil
				}
				var unknown *knownhosts.KeyError
				if !errors.As(e, &unknown) {
					return &HostKeyError{Code: "HOST_KEY_REJECTED"}
				}
				for _, entry := range unknown.Want {
					expected = append(expected, entry.Key.Type())
				}
				if len(expected) > 0 || target == endpoint {
					break
				}
			}
		}
		if ac.HostPin != "" {
			if fingerprint == ac.HostPin {
				return nil
			}
			return mismatch(nil)
		}
		if len(expected) > 0 {
			return mismatch(expected)
		}
		if _, isCert := k.(*ssh.Certificate); isCert {
			return &HostKeyError{Code: "HOST_KEY_REJECTED"}
		}
		if ac.HostKeys == nil {
			return &HostKeyError{Code: "HOST_KEY_UNKNOWN"}
		}
		// The callback also runs during SSH rekeying after the initial dial
		// context has expired. Give SQLite a bounded independent budget.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		algorithm, stored, e := ac.HostKeys.HostKey(ctx, endpoint)
		if e == nil && stored == "" {
			algorithm, stored, e = ac.HostKeys.BindHostKey(ctx, endpoint, k.Type(), fingerprint)
		}
		if e != nil || stored == "" {
			return &HostKeyError{Code: "HOST_KEY_STORE_FAILED"}
		}
		if stored != fingerprint || algorithm != k.Type() {
			return mismatch([]string{algorithm})
		}
		return nil
	}, nil
}
