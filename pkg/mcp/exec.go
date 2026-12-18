package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/cigar/sshmcp/pkg/sshmcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This is a UX guardrail for common mistakes, not a shell security boundary.
var manualSudo = regexp.MustCompile(`(?m)(?:^|[;&|(\n])[\t ]*(?:(?:/usr)?/bin/)?sudo(?:[\t ]|$)`)
var secretSyntax = regexp.MustCompile(`(?i)(?:authorization:|--password\b|(?:api[_-]?key|token|password|secret)\s*=|BEGIN .*PRIVATE KEY)`)

func (s *Server) resolve(ctx context.Context, id string) (*sshmcp.Session, error) {
	if id == "" || strings.HasPrefix(id, "serial-") {
		return nil, connectionInput("saved SSH connection_id required")
	}
	if sess, e := s.sessionManager.GetSessionByIDOrAlias(id); e == nil {
		return sess, nil
	}
	return s.openSSHConnection(ctx, map[string]any{"connection_id": id})
}

func toolFailure(body map[string]any) (*mcp.CallToolResult, any, error) {
	return failureResult(body), nil, nil
}

func failureResult(body obj) *mcp.CallToolResult {
	encoded, _ := json.Marshal(body)
	return &mcp.CallToolResult{IsError: true, Content: textContent(string(encoded))}
}

func (s *Server) handleSSHExec(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
	if failure := checkRemotePath(args, "working_dir", true); failure != nil {
		return failure, nil, nil
	}
	cmd := stringArg(args, "command")
	if strings.TrimSpace(cmd) == "" || strings.ContainsRune(cmd, 0) {
		return terminalError(fmt.Errorf("a nonempty command is required"))
	}
	if manualSudo.MatchString(cmd) {
		return toolFailure(map[string]any{"error": "USE_SUDO_FLAG", "operation_executed": false, "hint": "For authorized elevation send the intended command without sudo and set sudo=true. This elevates the whole command. Split mixed-privilege steps. Never pass a password."})
	}
	sudo, bg := boolArgDefault(args, "sudo", false), boolArgDefault(args, "background", false)
	sensitive := boolArgDefault(args, "sensitive", false) || secretSyntax.MatchString(cmd)
	if bg && (sudo || sensitive) {
		return toolFailure(map[string]any{"error": "BACKGROUND_REQUIRES_NON_SENSITIVE_USER_COMMAND", "operation_executed": false})
	}
	if ids, ok := args["connection_ids"].([]any); ok {
		if sudo || bg || len(ids) < 1 || len(ids) > 8 || hasAnyArg(args, "connection_id") {
			return terminalError(fmt.Errorf("batch requires 1–8 saved IDs, foreground and no sudo"))
		}
		seen := map[string]bool{}
		for _, v := range ids {
			id, _ := v.(string)
			if id == "" || seen[id] {
				return terminalError(fmt.Errorf("invalid or repeated batch ID"))
			}
			seen[id] = true
		}
		results := make([]map[string]any, len(ids))
		var wg sync.WaitGroup
		for i, v := range ids {
			wg.Add(1)
			go func() {
				defer wg.Done()
				a := maps.Clone(args)
				delete(a, "connection_ids")
				a["connection_id"] = v
				r, value, e := s.handleSSHExec(ctx, nil, a)
				item := map[string]any{"connection_id": v, "result": value}
				if e != nil {
					item["error"] = e.Error()
				} else if r.IsError {
					message := r.Content[0].(*mcp.TextContent).Text
					var detail map[string]any
					if json.Unmarshal([]byte(message), &detail) == nil && detail["error"] != nil {
						item["error"] = detail["error"]
						item["details"] = detail
					} else {
						item["error"] = message
					}
				}
				results[i] = item
			}()
		}
		wg.Wait()
		return terminalJSON(map[string]any{"results": results})
	}
	timeout := time.Duration(intArg(args, "timeout", 30)) * time.Second
	if !bg && timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	session, fail := s.activeSSHSession(ctx, stringArg(args, "connection_id"))
	if fail != nil {
		return fail, nil, nil
	}
	dir := stringArg(args, "working_dir")
	if bg {
		payload, e := launch(ctx, session, cmd, dir)
		if e != nil {
			if payload == nil {
				return terminalError(e)
			}
			payload["error"] = e.Error()
			return toolFailure(payload)
		}
		if w := s.recordSessionHistory(session, "exec", cmd, payload["task_id"].(string), "running", nil); w != "" {
			payload["history_warning"] = w
		}
		return terminalJSON(payload)
	}
	if ctx.Err() != nil {
		return connectionFailure(ctx.Err()), nil, nil
	}
	r, e := session.RunAs(ctx, cmd, dir, timeout, sudo)
	if e != nil {
		return toolFailure(map[string]any{"state": "unknown", "error": "OUTCOME_UNKNOWN", "retryable": false, "hint": "Do not replay the command."})
	}
	state := "success"
	switch {
	case r.TimedOut:
		state = "timeout"
	case r.ExitCode < 0:
		state = "unknown"
	case sudo && !r.SudoStarted:
		return toolFailure(map[string]any{"error": "SUDO_UNAVAILABLE", "operation_executed": false, "sudo_mode": session.SudoMode(), "retryable": false, "hint": "Stop. No command was started. Ask the operator to check sudo policy or local credential configuration outside chat. Never request or send a password."})
	case r.ExitCode != 0:
		state = "failed"
	}
	limit := boundedOutputLimit(numberArg(args, "max_output_chars"))
	stdout, stderr, cut := selectOutput(r.Stdout, r.Stderr, limit, stringArg(args, "output"))
	payload := map[string]any{"exit_code": r.ExitCode, "state": state, "stdout": stdout, "stderr": stderr, "execution_time": r.ExecutionTime, "truncated": r.Truncated || cut, "sudo": sudo}
	if state == "unknown" || state == "timeout" {
		payload["retryable"] = false
		payload["hint"] = "Remote outcome is uncertain. Inspect state before repeating the command."
	}
	if state == "failed" && !sudo && strings.Contains(strings.ToLower(stderr), "permission denied") {
		payload["hint"] = "If authorized, use sudo=true with a plain command. Check for partial effects first."
	}
	if !sensitive && !secretSyntax.MatchString(stdout) && !secretSyntax.MatchString(stderr) {
		input := cmd
		if sudo {
			input = "[sudo] " + cmd
		}
		if w := s.recordSessionHistory(session, "exec", input, stdout+stderr, state, &r.ExitCode); w != "" {
			payload["history_warning"] = w
		}
	}
	return terminalJSON(payload)
}

func selectOutput(out, errOut string, limit int, mode string) (string, string, bool) {
	trim := func(v string, n int) (string, bool) {
		a := []rune(v)
		if len(a) <= n {
			return v, false
		}
		switch mode {
		case "head":
			return string(a[:n]), true
		case "tail":
			return string(a[len(a)-n:]), true
		}
		if n < 10 {
			return string(a[len(a)-n:]), true
		}
		start := (n - 5) / 2
		return string(a[:start]) + "[…]\n " + string(a[len(a)-(n-start-5):]), true
	}
	n := min(len([]rune(errOut)), max(limit/3, limit-len([]rune(out))))
	se, cut := trim(errOut, n)
	so, cut2 := trim(out, limit-len([]rune(se)))
	return so, se, cut || cut2
}
