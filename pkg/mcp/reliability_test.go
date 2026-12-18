package mcp

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/cigar/sshmcp/internal/state"
	"github.com/cigar/sshmcp/pkg/sshmcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestPathErrorsBeforeDispatch(t *testing.T) {
	s, manager := setupTestServer(t)
	defer manager.Close()
	for _, test := range []struct {
		field, op string
		call      func(map[string]any) *mcp.CallToolResult
	}{
		{"remote_path", "upload", func(a map[string]any) *mcp.CallToolResult {
			r, _, _ := s.handleSFTPTransfer(t.Context(), nil, a)
			return r
		}},
		{"remote_path", "delete", func(a map[string]any) *mcp.CallToolResult {
			r, _, _ := s.handleSFTPManage(t.Context(), nil, a)
			return r
		}},
		{"working_dir", "exec", func(a map[string]any) *mcp.CallToolResult { r, _, _ := s.handleSSHExec(t.Context(), nil, a); return r }},
		{"working_dir", "terminal", func(a map[string]any) *mcp.CallToolResult {
			r, _, _ := s.handleTerminalOpen(t.Context(), nil, a)
			return r
		}},
	} {
		r := test.call(map[string]any{test.field: `\aa\aa`, "operation": test.op, "connection_id": "unknown"})
		require.True(t, r.IsError)
		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(r.Content[0].(*mcp.TextContent).Text), &body))
		require.Equal(t, false, body["operation_executed"])
		require.Equal(t, "INVALID_REMOTE_PATH", body["error"])
		if test.op == "delete" {
			require.NotContains(t, body, "suggested")
		} else {
			require.Equal(t, "/aa/aa", body["suggested"])
		}
	}
}

func TestHistoryFailureVisible(t *testing.T) {
	db, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	require.NoError(t, err)
	s := &Server{stateStore: db}
	session := &sshmcp.Session{ID: "runtime", Alias: "test"}
	require.Equal(t, historyWarning, s.recordSessionHistory(session, "exec", "example", "", "ok", nil))
	require.NoError(t, db.CreateProfile(state.ConnectionProfile{ID: "test", Description: "description"}))
	require.Empty(t, s.recordSessionHistory(session, "exec", "example", "", "ok", nil))
	require.NoError(t, db.Close())
	require.Equal(t, historyWarning, s.recordSessionHistory(session, "terminal", "example", "", "ok", nil))
}
