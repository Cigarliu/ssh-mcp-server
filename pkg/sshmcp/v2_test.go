package sshmcp

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestV2EditConcurrent(t *testing.T) {
	t.Chdir(t.TempDir())
	const name = "中文 file.txt"
	before := []byte("\ufeffabc\r\n内容\r\n")
	require.NoError(t, os.WriteFile(name, before, 0600))
	s := fileSession(t)
	read, e := s.ReadText(name, 2, 2, 300, "")
	require.NoError(t, e)
	require.Equal(t, "内容\r\n", read["content"])
	require.Equal(t, "CRLF", read["line_ending"])
	version := read["revision"].(string)
	patch := Patch{Expected: version, Preview: true, Edits: []Edit{{Old: "abc\n", New: "new\n"}}}
	result, e := s.EditText(t.Context(), name, patch)
	require.NoError(t, e)
	require.Contains(t, result["diff"], "+new")
	check, e := os.ReadFile(name)
	require.NoError(t, e)
	require.Equal(t, before, check)
	patch.Preview = false
	const count = 8
	replies := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		session := fileSession(t)
		session.policy.LockBase = filepath.Join("state")
		wg.Add(1)
		go func() { defer wg.Done(); _, e := session.EditText(t.Context(), name, patch); replies <- e }()
	}
	wg.Wait()
	close(replies)
	winners := 0
	for e := range replies {
		if e == nil {
			winners++
		} else {
			var c *Conflict
			require.ErrorAs(t, e, &c)
		}
	}
	require.Equal(t, 1, winners)
	after, e := os.ReadFile(name)
	require.NoError(t, e)
	require.Equal(t, "\ufeffnew\r\n内容\r\n", string(after))
	patch.Expected = revision(after)
	patch.Edits = []Edit{{Old: "new", New: "changed"}, {Old: "absent", New: "failed"}}
	_, e = s.EditText(t.Context(), name, patch)
	require.ErrorContains(t, e, "MATCH_COUNT")
	check, e = os.ReadFile(name)
	require.NoError(t, e)
	require.Equal(t, after, check)
	patch.Edits = patch.Edits[:1]
	patch.Backup = true
	result, e = s.EditText(t.Context(), name, patch)
	require.NoError(t, e)
	_, e = s.EditText(t.Context(), name, Patch{Restore: result["backup_path"].(string), Expected: result["revision"].(string)})
	require.NoError(t, e)
	check, e = os.ReadFile(name)
	require.NoError(t, e)
	require.Equal(t, after, check)
}

func TestV2Document(t *testing.T) {
	for _, enc := range []string{"utf-8", "utf-8-bom", "utf-16le", "utf-16be"} {
		d := document{encoding: enc}
		text := "中文🙂\n重复重复\n"
		v, e := decodeDocument(d.encode(text))
		require.NoError(t, e)
		require.Equal(t, enc, v.encoding)
		require.Equal(t, text, v.text)
		_, e = v.apply([]Edit{{Old: "重复", New: "a"}})
		require.ErrorContains(t, e, "MATCH_COUNT")
		raw, e := v.apply([]Edit{{Old: "重复", New: "a", Count: 2}})
		require.NoError(t, e)
		require.Equal(t, d.encode("中文🙂\naa\n"), raw)
	}
	_, e := decodeDocument([]byte{0, 1})
	require.Error(t, e)
}

func TestV2Sync(t *testing.T) {
	t.Chdir(t.TempDir())
	s := fileSession(t)
	ctx := t.Context()
	require.NoError(t, os.MkdirAll("src/sub dir/empty", 0700))
	for _, f := range []string{"src/a", "src/skip.log", "src/sub dir/b"} {
		require.NoError(t, os.WriteFile(f, []byte("aa"), 0600))
	}
	o := SyncOptions{DryRun: true, Exclude: []string{"*.log"}}
	result, e := s.Sync(ctx, "src", "dest", o)
	require.NoError(t, e)
	require.Equal(t, 2, result["scanned"])
	require.NoDirExists(t, "dest")
	o.DryRun = false
	o.Plan = result["plan_revision"].(string)
	_, e = s.Sync(ctx, "src", "dest", o)
	require.NoError(t, e)
	require.NoFileExists(t, "dest/skip.log")
	require.DirExists(t, "dest/sub dir/empty")
	o.Plan = ""
	result, e = s.Sync(ctx, "src", "dest", o)
	require.NoError(t, e)
	require.Equal(t, 2, result["unchanged"])
	require.NoError(t, os.WriteFile("src/a", []byte("bb"), 0600))
	require.NoError(t, os.WriteFile("dest/extra", []byte("backup"), 0600))
	_, e = s.Sync(ctx, "src", "dest", o)
	require.ErrorContains(t, e, "overwrite")
	o.Overwrite = true
	o.DeleteExtra = true
	_, e = s.Sync(ctx, "src", "dest", o)
	require.ErrorContains(t, e, "preview")
	o.DryRun = true
	result, e = s.Sync(ctx, "src", "dest", o)
	require.NoError(t, e)
	o.DryRun = false
	o.Plan = result["plan_revision"].(string)
	require.NoError(t, os.WriteFile("dest/extra", []byte("new"), 0600))
	_, e = s.Sync(ctx, "src", "dest", o)
	require.ErrorContains(t, e, "VERSION_CONFLICT")
	require.FileExists(t, "dest/extra")
	o.DryRun = true
	result, e = s.Sync(ctx, "src", "dest", o)
	require.NoError(t, e)
	o.DryRun = false
	o.Plan = result["plan_revision"].(string)
	_, e = s.Sync(ctx, "src", "dest", o)
	require.NoError(t, e)
	require.NoFileExists(t, "dest/extra")
	b, e := os.ReadFile("dest/a")
	require.NoError(t, e)
	require.Equal(t, "bb", string(b))
	require.NoError(t, s.Rename("dest/a", "dest/b"))
	require.Error(t, s.Rename("dest/b", "dest/sub dir/b"))
	entries, e := s.ListPage("dest", true, 0, 10)
	require.NoError(t, e)
	found := false
	for _, v := range entries {
		if v.Name == "sub dir/b" {
			found = true
		}
	}
	require.True(t, found)
	s.policy.MaxFileSize = 1
	_, e = s.UploadFile("src/a", "too-large", false, false)
	require.ErrorContains(t, e, "FILE_TOO_LARGE")
}

func TestV2HostVerification(t *testing.T) {
	create := func() ssh.PublicKey {
		pub, _, e := ed25519.GenerateKey(rand.Reader)
		require.NoError(t, e)
		key, e := ssh.NewPublicKey(pub)
		require.NoError(t, e)
		return key
	}
	valid, other := create(), create()
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2022}
	f := filepath.Join(t.TempDir(), "known_hosts")
	require.NoError(t, os.WriteFile(f, []byte(knownhosts.Line([]string{addr.String()}, valid)+"\n"), 0600))
	for _, a := range []*AuthConfig{{KnownHosts: f}, {HostPin: ssh.FingerprintSHA256(valid)}} {
		cb, e := verifier(a)
		require.NoError(t, e)
		require.NoError(t, cb(addr.String(), addr, valid))
		require.ErrorContains(t, cb(addr.String(), addr, other), "HOST_KEY_MISMATCH")
	}
}

func TestV2Buffer(t *testing.T) {
	var b outputBuffer
	for i := 0; i < 1024; i++ {
		_, _ = b.Write(bytes.Repeat([]byte("a"), 8192))
	}
	b.Write([]byte("last error"))
	out, cut := b.snapshot()
	require.True(t, cut)
	require.True(t, strings.HasSuffix(out, "last error"))
	require.Less(t, len(out), 132000)
}

func TestV2Activity(t *testing.T) {
	sm := &SessionManager{config: ManagerConfig{LockBase: filepath.Join(t.TempDir(), "db")}}
	a, e := sm.announce("profile")
	require.NoError(t, e)
	b, e := sm.announce("profile")
	require.NoError(t, e)
	active, e := sm.SharedActivity("profile")
	require.NoError(t, e)
	require.True(t, active)
	require.NoError(t, a.Close())
	active, e = sm.SharedActivity("profile")
	require.NoError(t, e)
	require.True(t, active)
	require.NoError(t, b.Close())
	active, e = sm.SharedActivity("profile")
	require.NoError(t, e)
	require.False(t, active)
}

func TestV2CheckedUpload(t *testing.T) {
	t.Chdir(t.TempDir())
	s := fileSession(t)
	require.NoError(t, os.WriteFile("local", []byte("new"), 0600))
	require.NoError(t, os.WriteFile("dest", []byte("changed"), 0600))
	_, e := s.UploadChecked(t.Context(), "local", "dest", false, true, revision([]byte("old")))
	require.ErrorContains(t, e, "VERSION_CONFLICT")
	v, e := os.ReadFile("dest")
	require.NoError(t, e)
	require.Equal(t, "changed", string(v))
	_, e = s.UploadChecked(t.Context(), "local", "dest", false, true, revision(v))
	require.NoError(t, e)
}
