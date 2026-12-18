package mcp

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/cigar/sshmcp/pkg/sshmcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func decodeArgs(args map[string]any, target any) error {
	encoded, err := json.Marshal(args)
	if err != nil {
		return err
	}
	return json.Unmarshal(encoded, target)
}

func report(result map[string]any, err error) (*mcp.CallToolResult, any, error) {
	if err == nil {
		return terminalJSON(result)
	}
	if result == nil {
		result = map[string]any{}
	}
	result["error"] = err.Error()
	var conflict *sshmcp.Conflict
	if errors.As(err, &conflict) {
		result["error"] = "VERSION_CONFLICT"
		result["expected_revision"] = conflict.Expected
		result["current_revision"] = conflict.Current
		result["hint"] = "Read the latest revision and review changes before reapplying."
	}
	return toolFailure(result)
}

func (s *Server) handleRead(ctx context.Context, _ *mcp.CallToolRequest, a map[string]any) (*mcp.CallToolResult, any, error) {
	if f := checkRemotePath(a, "path", false); f != nil {
		return f, nil, nil
	}
	sess, fail := s.activeSSHSession(ctx, stringArg(a, "connection_id"))
	if fail != nil {
		return fail, nil, nil
	}
	return report(sess.ReadText(stringArg(a, "path"), intArg(a, "start_line", 1), intArg(a, "end_line", 0), intArg(a, "max_chars", 12000), stringArg(a, "contains")))
}

func (s *Server) handleEdit(ctx context.Context, _ *mcp.CallToolRequest, a map[string]any) (*mcp.CallToolResult, any, error) {
	if f := checkRemotePath(a, "path", false); f != nil {
		return f, nil, nil
	}
	var patch sshmcp.Patch
	if e := decodeArgs(a, &patch); e != nil {
		return terminalError(e)
	}
	sess, fail := s.activeSSHSession(ctx, stringArg(a, "connection_id"))
	if fail != nil {
		return fail, nil, nil
	}
	return report(sess.EditText(ctx, stringArg(a, "path"), patch))
}
