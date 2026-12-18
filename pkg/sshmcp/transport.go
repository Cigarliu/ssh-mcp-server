package sshmcp

import (
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
)

// Only the initializer holds filesMu across network calls. Close can always
// interrupt it by closing the underlying SSH connection.
func (s *Session) ensureFiles() error {
	s.filesMu.Lock()
	defer s.filesMu.Unlock()
	s.mu.Lock()
	if s.State == SessionStateClosed {
		s.mu.Unlock()
		return fmt.Errorf("session closed")
	}
	if s.SFTPClient != nil {
		s.mu.Unlock()
		return nil
	}
	client := s.SSHClient
	s.mu.Unlock()
	if client == nil {
		return fmt.Errorf("SFTP unavailable")
	}
	c, err := sftp.NewClient(client)
	if err != nil {
		return fmt.Errorf("SFTP_UNAVAILABLE: SSH commands may still work: %w", err)
	}
	s.mu.Lock()
	if s.State == SessionStateClosed {
		s.mu.Unlock()
		c.Close()
		return fmt.Errorf("session closed")
	}
	s.SFTPClient = c
	s.mu.Unlock()
	return nil
}

func (s *Session) Capabilities() []string {
	_ = s.ensureFiles()
	return s.KnownCapabilities()
}

func (s *Session) KnownCapabilities() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := []string{"exec", "terminal", "tui"}
	if s.SFTPClient != nil {
		names = append(names, "files")
		for _, ext := range []string{"hardlink", "posix-rename", "fsync"} {
			if _, ok := s.SFTPClient.HasExtension(ext + "@openssh.com"); ok {
				names = append(names, ext)
			}
		}
	}
	return names
}

func (s *Session) Environment(ctx context.Context, refresh bool) map[string]any {
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	if s.environment != nil && !refresh {
		return s.environment
	}
	// Use a fixed read-only probe. Do not enumerate environment variables.
	probe := `printf 'os=%s\narch=%s\nshell=%s\ncwd=%s\n' "$(uname -s)" "$(uname -m)" "$SHELL" "$PWD"
if test -r /etc/os-release; then sed -n 's/^ID=/distribution=/p' /etc/os-release; fi
for p in python3 rsync sudo systemctl busybox sha256sum setsid nohup; do
 if command -v "$p" >/dev/null 2>&1; then echo "$p=yes"; else echo "$p=no"; fi
done`
	env := map[string]any{"path_style": "posix"}
	r, e := s.Run(ctx, probe, "", 4*time.Second)
	if e != nil || r.ExitCode != 0 {
		return env
	}
	for _, line := range strings.Split(r.Stdout, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || len(v) > 512 {
			continue
		}
		switch k {
		case "os", "arch", "shell", "cwd", "distribution":
			env[k] = strings.Trim(v, "\"")
		case "python3", "rsync", "sudo", "systemctl", "busybox", "sha256sum", "setsid", "nohup":
			env[k] = v == "yes"
		}
	}
	s.environment = env
	return env
}

// Forwards are process-local, loopback-only on both ends and close with SSH.
type forward struct {
	net.Listener
	stop context.CancelFunc
}

func (s *Session) Forward(port int) (int, error) {
	if port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid remote port")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.State == SessionStateClosed {
		return 0, fmt.Errorf("session closed")
	}
	if s.forwards == nil {
		s.forwards = map[int]*forward{}
	}
	if f := s.forwards[port]; f != nil {
		return f.Addr().(*net.TCPAddr).Port, nil
	}
	if len(s.forwards) >= 8 {
		return 0, fmt.Errorf("forward limit reached")
	}
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return 0, e
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.forwards[port] = &forward{l, func() { cancel(); l.Close() }}
	go func() {
		slots := make(chan struct{}, 16)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			select {
			case slots <- struct{}{}:
			default:
				c.Close()
				continue
			}
			go func() {
				defer func() { <-slots }()
				defer c.Close()
				timeout, done := context.WithTimeout(ctx, 15*time.Second)
				defer done()
				peer, err := s.SSHClient.DialContext(timeout, "tcp", "127.0.0.1:"+strconv.Itoa(port))
				if err != nil {
					return
				}
				defer peer.Close()
				stop := context.AfterFunc(ctx, func() { c.Close(); peer.Close() })
				defer stop()
				go func() {
					io.Copy(peer, c)
					if w, ok := peer.(interface{ CloseWrite() error }); ok {
						w.CloseWrite()
					}
				}()
				io.Copy(c, peer)
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, nil
}
