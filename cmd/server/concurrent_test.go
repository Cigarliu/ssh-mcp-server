package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cigar/sshmcp/internal/config"
	"github.com/stretchr/testify/require"
)

func TestSimultaneousFirstStart(t *testing.T) {
	home := t.TempDir()
	cfg := filepath.Join(home, ".sshmcp", "config.yaml")
	n := 4
	if os.Getenv("SSHMCP_STRESS") == "1" {
		n = 20
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStdioInitializeHasNoLogLines$", "--", "-config", cfg)
			cmd.Dir = home
			cmd.Env = append(os.Environ(), "SSHMCP_SERVER_TEST_HELPER=1", "HOME="+home, "USERPROFILE="+home)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Error(err)
				return
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Error(err)
				return
			}
			<-start
			if err = cmd.Start(); err != nil {
				t.Error(err)
				return
			}
			_, err = fmt.Fprintln(in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"parallel","version":"1"}}}`)
			if err != nil {
				t.Error(err)
			}
			scanner := bufio.NewScanner(out)
			ok := false
			for scanner.Scan() {
				var message struct {
					ID     *int
					Method string
					Result json.RawMessage
				}
				if err := json.Unmarshal(scanner.Bytes(), &message); err != nil {
					t.Errorf("unexpected stdout %q", scanner.Text())
					break
				}
				if message.ID == nil && message.Method != "" {
					continue
				}
				ok = message.ID != nil && *message.ID == 1 && len(message.Result) > 0
				if !ok {
					t.Errorf("unexpected initialize response %q", scanner.Text())
				}
				break
			}
			in.Close()
			for scanner.Scan() {
			}
			if err := cmd.Wait(); err != nil || !ok {
				t.Errorf("child %d initialization: %v, %s", i, err, stderr.String())
			}
		}()
	}
	close(start)
	wg.Wait()
	require.FileExists(t, cfg)
	require.FileExists(t, filepath.Join(home, ".sshmcp", "state.db"))
	loaded, err := config.LoadConfig(cfg)
	require.NoError(t, err)
	require.Equal(t, 100, loaded.Session.MaxSessions)
	require.Equal(t, "stderr", loaded.Logging.Output)
	t.Logf("%d MCP processes initialized against the same new configuration", n)
}
