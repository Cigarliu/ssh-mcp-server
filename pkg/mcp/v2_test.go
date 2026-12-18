package mcp

import (
	"strings"
	"testing"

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
