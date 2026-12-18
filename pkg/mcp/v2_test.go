package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"

	"strings"
	"testing"

	"github.com/cigar/sshmcp/internal/state"
	"github.com/cigar/sshmcp/pkg/sshmcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestV2SudoGuard(t *testing.T) {
	s, m := setupTestServer(t)
	defer m.Close()
	for _, cmd := range []string{"sudo id", " \tsudo -n id", "id; sudo -n whoami", "sudo -S cat file", "echo 'test' | sudo -S whoami", "/usr/bin/sudo id"} {
		r, _, e := s.handleSSHExec(t.Context(), nil, obj{"command": cmd, "sudo": true})
		require.NoError(t, e)
		require.True(t, r.IsError)
		msg := r.Content[0].(*mcp.TextContent).Text
		require.Contains(t, msg, "USE_SUDO_FLAG")
		require.NotContains(t, msg, cmd)
	}
	require.False(t, manualSudo.MatchString("echo sudo"))
	r, _, e := s.handleSSHExec(t.Context(), nil, obj{"command": "id", "background": true, "sudo": true})
	require.NoError(t, e)
	require.True(t, r.IsError)
	require.False(t, jobPattern.MatchString("job-../../bad"))
	out, stderr, cut := selectOutput("first"+strings.Repeat("中", 1000)+"last", "stderr", 45, "both")
	require.True(t, cut)
	require.Contains(t, out, "first")
	require.Contains(t, out, "last")
	require.Equal(t, "stderr", stderr)
}

func TestConnectionFailureIsOpaque(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{fmt.Errorf("dial tcp 192.0.2.5:22: %w", context.DeadlineExceeded), "CONNECTION_TIMEOUT"},
		{&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("sensitive")}, "TARGET_UNREACHABLE"},
		{fmt.Errorf("sensitive: %w", &sshmcp.HostKeyError{Code: "HOST_KEY_MISMATCH"}), "CONNECTION_BLOCKED"},
		{errors.New("C:/sensitive/.ssh/known_hosts: SHA256:secret"), "CONNECTION_BLOCKED"},
		{errors.New("ssh: handshake failed: unable to authenticate sensitive"), "CONNECTION_BLOCKED"},
		{state.ErrProfileMissing, "PROFILE_NOT_FOUND"},
	} {
		r := connectionFailure(tc.err)
		require.True(t, r.IsError)
		msg := r.Content[0].(*mcp.TextContent).Text
		for _, secret := range []string{"HOST_KEY", "known_hosts", "SHA256:", "sensitive", "192.0.2.5", "handshake"} {
			require.NotContains(t, msg, secret)
		}
		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(msg), &body))
		require.Equal(t, tc.code, body["error"])
		require.Equal(t, false, body["retryable"])
		require.Equal(t, false, body["operation_executed"])
		require.Equal(t, tc.code == "PROFILE_NOT_FOUND", strings.Contains(msg, "connection_list"))
	}
}
