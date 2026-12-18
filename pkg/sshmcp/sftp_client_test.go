package sshmcp

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/stretchr/testify/require"
)

// Use wire packets and a real filesystem. Each session has its own transport.
func fileSession(t *testing.T) *Session {
	t.Helper()
	return recordingSession(t, io.Discard)
}

func recordingSession(t *testing.T, wire io.Writer) *Session {
	t.Helper()
	a, b := net.Pipe()
	server, err := sftp.NewServer(a)
	require.NoError(t, err)
	done := make(chan struct{})
	go func() { defer close(done); defer a.Close(); _ = server.Serve() }()
	client, err := sftp.NewClientPipe(b, struct {
		io.Writer
		io.Closer
	}{io.MultiWriter(wire, b), b})
	require.NoError(t, err)
	t.Cleanup(func() { b.Close(); a.Close(); <-done; server.Close() })
	return &Session{SFTPClient: client}
}

func TestDirectoryRoundTrip(t *testing.T) {
	t.Chdir(t.TempDir())
	s := fileSession(t)
	count := 10
	if os.Getenv("SSHMCP_STRESS") == "1" {
		count = 1000
	}
	require.NoError(t, os.MkdirAll("source/中文 空格/empty", 0700))
	for i := 0; i < count; i++ {
		require.NoError(t, os.WriteFile(fmt.Sprintf("source/中文 空格/%04d.txt", i), []byte(fmt.Sprint(i)), 0600))
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.UploadFile("source", "remote/a/b", true, false)
		if err == nil {
			_, err = s.DownloadFile("remote/a/b", "download", true, false)
		}
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("directory transfer stalled")
	}
	for _, d := range []string{"remote/a/b", "download"} {
		require.DirExists(t, d+"/中文 空格/empty")
		for i := 0; i < count; i++ {
			data, err := os.ReadFile(fmt.Sprintf("%s/中文 空格/%04d.txt", d, i))
			require.NoError(t, err)
			require.Equal(t, fmt.Sprint(i), string(data))
		}
	}
}

func TestRejectAmbiguousRemotePaths(t *testing.T) {
	t.Chdir(t.TempDir())
	s := fileSession(t)
	require.NoError(t, os.WriteFile("source", []byte("a"), 0600))
	for _, p := range []string{`\aa\aa`, `sub\dir/file`, `C:/Users/test`, `\\host\share`, "ok\nother", ""} {
		require.ErrorContains(t, s.MakeDirectory(p, true, 0755), "INVALID_REMOTE_PATH")
		_, err := s.UploadFile("source", p, true, false)
		require.ErrorContains(t, err, "INVALID_REMOTE_PATH")
		_, err = s.DownloadFile(p, "out", true, false)
		require.ErrorContains(t, err, "INVALID_REMOTE_PATH")
		require.ErrorContains(t, s.RemoveFile(p, true), "INVALID_REMOTE_PATH")
	}
	files, err := os.ReadDir(".")
	require.NoError(t, err)
	require.Len(t, files, 1)
}

func TestConcurrentPublish(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, upload := range []bool{false, true} {
		for _, overwrite := range []bool{false, true} {
			dest := fmt.Sprintf("target-%v-%v", upload, overwrite)
			const n = 12
			var wg sync.WaitGroup
			start := make(chan struct{})
			results := make(chan error, n)
			for i := 0; i < n; i++ {
				s := fileSession(t)
				src := fmt.Sprintf("input-%d", i)
				require.NoError(t, os.WriteFile(src, bytes.Repeat([]byte{byte(i)}, 128*1024+i), 0600))
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					var err error
					if upload {
						_, err = s.UploadFile(src, dest, true, overwrite)
					} else {
						_, err = s.DownloadFile(src, dest, true, overwrite)
					}
					results <- err
				}()
			}
			close(start)
			wg.Wait()
			close(results)
			successes := 0
			for err := range results {
				if err == nil {
					successes++
				} else if overwrite {
					t.Error(err)
				}
			}
			if overwrite {
				require.Equal(t, n, successes)
			} else {
				require.Equal(t, 1, successes)
			}
			data, err := os.ReadFile(dest)
			require.NoError(t, err)
			require.NotEmpty(t, data)
			require.Equal(t, 128*1024+int(data[0]), len(data))
			require.True(t, bytes.Equal(data, bytes.Repeat(data[:1], len(data))))
			leftovers, _ := filepath.Glob(".sshmcp-*")
			require.Empty(t, leftovers)
		}
	}
}

// Inspect the SFTP request bytes before the test server can translate paths
// to its own OS conventions. This catches regressions even on Windows CI.
func TestRemotePathsOnWire(t *testing.T) {
	t.Chdir(t.TempDir())
	var sent bytes.Buffer
	s := recordingSession(t, &sent)
	require.NoError(t, os.MkdirAll("local/sub", 0700))
	require.NoError(t, os.WriteFile("local/sub/f", []byte("ok"), 0600))
	_, err := s.UploadFile(filepath.Join("local", "sub", "f"), "remote/dir/single", true, false)
	require.NoError(t, err)
	_, err = s.UploadFile("local", "remote/tree", true, false)
	require.NoError(t, err)
	require.Contains(t, sent.String(), "remote/dir/single")
	require.Contains(t, sent.String(), "remote/tree/sub/f")
	require.NotContains(t, sent.String(), `remote\`)
	require.NotContains(t, sent.String(), `tree\sub`)
}

func TestDeleteAndDownloadBoundaries(t *testing.T) {
	t.Chdir(t.TempDir())
	s := fileSession(t)
	for _, p := range []string{"/", ".", "..", "foo/../", "foo/."} {
		require.Error(t, s.RemoveFile(p, true))
	}
	require.NoError(t, os.MkdirAll("src/sub", 0700))
	require.NoError(t, os.WriteFile("src/sub/f", []byte("ok"), 0600))
	_, err := s.DownloadFile("src", "missing", false, false)
	require.Error(t, err)
	require.NoDirExists(t, "missing")
	require.NoError(t, os.Mkdir("dest", 0700))
	require.NoError(t, os.Mkdir("outside", 0700))
	if err := os.Symlink(filepath.Join("..", "outside"), "dest/sub"); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err = s.DownloadFile("src", "dest", true, true)
	require.Error(t, err)
	require.NoFileExists(t, "outside/f")
	require.NoError(t, os.Symlink("src", "link"))
	require.NoError(t, s.RemoveFile("link", true))
	require.FileExists(t, "src/sub/f")
}

func TestAdmissionAndIdleCleanup(t *testing.T) {
	cfg := DefaultManagerConfig(initTestLogger())
	cfg.MaxSessionsPerHost = 1
	sm := NewSessionManager(cfg)
	defer sm.Close()
	_, err := sm.reserve("machine", "lab")
	require.NoError(t, err)
	_, err = sm.reserve("machine", "other")
	require.ErrorContains(t, err, "maximum sessions per host")
	_, err = sm.reserve("another", "lab")
	require.ErrorContains(t, err, "opening")
	session := &Session{ID: "test", inFlight: 1}
	sm.sessions.Store(session.ID, session)
	sm.cleanupExpiredSessions()
	require.Equal(t, 1, sm.CountSessions())
	session.endIO()
	sm.cleanupExpiredSessions()
	require.Zero(t, sm.CountSessions())
}

type busyRename struct {
	calls   int
	stage   string
	failure error
}

func (b *busyRename) PosixRename(string, string) error {
	b.calls++
	if b.calls == 1 {
		return b.failure
	}
	return nil
}
func (b *busyRename) Lstat(string) (os.FileInfo, error) { return os.Lstat(b.stage) }

func TestReplaceRetriesOnlyConfirmedFailure(t *testing.T) {
	stage := filepath.Join(t.TempDir(), "stage")
	require.NoError(t, os.WriteFile(stage, []byte("ready"), 0600))
	failure := &sftp.StatusError{Code: uint32(sftp.ErrSSHFxFailure)}
	client := &busyRename{stage: stage, failure: failure}
	require.NoError(t, replaceRemote(client, "tmp", "dest"))
	require.Equal(t, 2, client.calls)
	for _, err := range []error{io.EOF, os.ErrPermission, &sftp.StatusError{Code: uint32(sftp.ErrSSHFxPermissionDenied)}} {
		client = &busyRename{stage: stage, failure: err}
		require.ErrorIs(t, replaceRemote(client, "tmp", "dest"), err)
		require.Equal(t, 1, client.calls)
	}
	require.NoError(t, os.Remove(stage))
	client = &busyRename{stage: stage, failure: failure}
	require.ErrorIs(t, replaceRemote(client, "tmp", "dest"), failure)
	require.Equal(t, 1, client.calls)
}
