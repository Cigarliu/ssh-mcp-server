package sshmcp

import (
	"bytes"
	"fmt"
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
	a, b := net.Pipe()
	server, err := sftp.NewServer(a)
	require.NoError(t, err)
	done := make(chan struct{})
	go func() { defer close(done); defer a.Close(); _ = server.Serve() }()
	client, err := sftp.NewClientPipe(b, b)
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
