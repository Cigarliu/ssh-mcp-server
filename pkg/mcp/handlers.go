package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/cigar/sshmcp/pkg/sshmcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultMaxOutputChars = 12000
	maxTerminalRows       = 100
	maxTerminalCols       = 240
	maxDirectoryEntries   = 200
)

func truncateCommandOutput(stdout, stderr string, limit int) (string, string, bool) {
	stdout, stdoutTruncated := truncateText(stdout, limit)
	remaining := limit - len([]rune(stdout))
	if remaining < 0 {
		remaining = 0
	}
	stderr, stderrTruncated := truncateText(stderr, remaining)
	return stdout, stderr, stdoutTruncated || stderrTruncated
}

func truncateText(text string, limit int) (string, bool) {
	runes := []rune(text)
	if len(runes) <= limit {
		return text, false
	}
	return string(runes[:limit]), true
}

func boundedOutputLimit(value float64) int {
	if value >= 1 && value <= defaultMaxOutputChars && value == float64(int(value)) {
		return int(value)
	}
	return defaultMaxOutputChars
}

func directoryEntryLimit(value float64) int {
	if value < 1 {
		return 100
	}
	if value > maxDirectoryEntries {
		return maxDirectoryEntries
	}
	return int(value)
}

func terminalDimension(name string, value float64, defaultValue, maximum uint16) (uint16, error) {
	if value == 0 && defaultValue > 0 {
		return defaultValue, nil
	}
	if value < 1 || value > float64(maximum) || value != float64(int(value)) {
		return 0, fmt.Errorf("%s must be an integer from 1 to %d", name, maximum)
	}
	return uint16(value), nil
}

func (s *Server) activeSSHSession(connectionID string) (*sshmcp.Session, *mcp.CallToolResult) {
	session, err := s.resolve(connectionID)
	if err != nil {
		return nil, &mcp.CallToolResult{
			Content: textContent(fmt.Sprintf("Connection not found: %v\nHint: Use connection_list to see active connections", err)),
			IsError: true,
		}
	}
	return session, nil
}

// handleSFTPTransfer performs one upload or download through a unified connection_id.
func (s *Server) handleSFTPTransfer(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
	operation := stringArg(args, "operation")
	if operation != "upload" && operation != "download" && operation != "sync" {
		return &mcp.CallToolResult{Content: textContent("operation must be upload, download or sync"), IsError: true}, nil, nil
	}
	if failure := checkRemotePath(args, "remote_path", false); failure != nil {
		return failure, nil, nil
	}
	session, failure := s.activeSSHSession(stringArg(args, "connection_id"))
	if failure != nil {
		return failure, nil, nil
	}

	createDirs := boolArgDefault(args, "create_dirs", true)
	overwrite := boolArgDefault(args, "overwrite", false)
	localPath := stringArg(args, "local_path")
	if strings.TrimSpace(localPath) == "" {
		return terminalError(fmt.Errorf("local_path is required"))
	}
	remotePath := stringArg(args, "remote_path")

	if operation != "upload" && hasAnyArg(args, "expected_revision") {
		return terminalError(fmt.Errorf("expected_revision is for file uploads"))
	}
	if operation != "sync" && hasAnyArg(args, "dry_run", "exclude", "delete_extra", "plan_revision", "strategy") {
		return terminalError(fmt.Errorf("sync options require operation=sync"))
	}
	switch operation {
	case "sync":
		var o sshmcp.SyncOptions
		if err := decodeArgs(args, &o); err != nil {
			return terminalError(err)
		}
		result, e := session.Sync(ctx, localPath, remotePath, o)
		return report(result, e)
	case "upload":
		result, err := session.UploadChecked(ctx, localPath, remotePath, createDirs, overwrite, stringArg(args, "expected_revision"))
		if err != nil {
			return report(nil, err)
		}
		return transferResponse("upload", localPath, remotePath, result)
	case "download":
		result, err := session.DownloadFile(remotePath, localPath, createDirs, overwrite)
		if err != nil {
			return &mcp.CallToolResult{Content: textContent(fmt.Sprintf("Download failed: %v", err)), IsError: true}, nil, nil
		}
		return transferResponse("download", localPath, remotePath, result)
	}

	return &mcp.CallToolResult{Content: textContent("operation must be upload, download or sync"), IsError: true}, nil, nil
}

func transferResponse(op, local, remote string, result *sshmcp.FileTransferResult) (*mcp.CallToolResult, any, error) {
	return terminalJSON(obj{"operation": op, "status": result.Status, "local_path": local, "remote_path": remote,
		"bytes_transferred": result.BytesTransferred, "duration": result.Duration, "speed": result.Speed})
}

// handleSFTPManage performs one task-oriented remote path operation.
func (s *Server) handleSFTPManage(_ context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
	operation := stringArg(args, "operation")
	if operation != "stat" && operation != "rename" && operation != "list" && operation != "mkdir" && operation != "delete" {
		return &mcp.CallToolResult{Content: textContent("expected list, stat, mkdir, rename, or delete"), IsError: true}, nil, nil
	}
	if failure := checkRemotePath(args, "remote_path", operation == "list"); failure != nil {
		return failure, nil, nil
	}
	session, failure := s.activeSSHSession(stringArg(args, "connection_id"))
	if failure != nil {
		return failure, nil, nil
	}

	remotePath := stringArg(args, "remote_path")
	switch operation {
	case "stat":
		info, e := session.GetFileInfo(remotePath)
		if e != nil {
			return terminalError(e)
		}
		return terminalJSON(info)
	case "rename":
		if fail := checkRemotePath(args, "destination", false); fail != nil {
			return fail, nil, nil
		}
		dest := stringArg(args, "destination")
		if e := session.Rename(remotePath, dest); e != nil {
			return terminalError(e)
		}
		return terminalJSON(map[string]any{"renamed": true, "destination": dest})
	case "list":
		if remotePath == "" {
			remotePath = "/"
		}
		limit := directoryEntryLimit(numberArg(args, "limit"))
		offset := intArg(args, "offset", 0)
		files, err := session.ListPage(remotePath, boolArgDefault(args, "recursive", false), offset, limit+1)
		if err != nil {
			return terminalError(err)
		}
		truncated := len(files) > limit
		if truncated {
			files = files[:limit]
		}
		return terminalJSON(map[string]any{"entries": files, "next_offset": offset + len(files), "truncated": truncated})
	case "mkdir":
		if remotePath == "" {
			return &mcp.CallToolResult{Content: textContent("remote_path is required for mkdir"), IsError: true}, nil, nil
		}
		mode, err := directoryMode(stringArgDefault(args, "mode", "0755"))
		if err != nil {
			return &mcp.CallToolResult{Content: textContent(err.Error()), IsError: true}, nil, nil
		}
		if err := session.MakeDirectory(remotePath, boolArgDefault(args, "recursive", true), mode); err != nil {
			return &mcp.CallToolResult{Content: textContent(fmt.Sprintf("Mkdir failed: %v", err)), IsError: true}, nil, nil
		}
		return terminalJSON(obj{"directory": remotePath, "status": "success"})
	case "delete":
		if remotePath == "" {
			return &mcp.CallToolResult{Content: textContent("remote_path is required for delete"), IsError: true}, nil, nil
		}
		if err := session.RemoveFile(remotePath, boolArgDefault(args, "recursive", false)); err != nil {
			return &mcp.CallToolResult{Content: textContent(fmt.Sprintf("Delete failed: %v", err)), IsError: true}, nil, nil
		}
		return terminalJSON(obj{"deleted": remotePath, "status": "success"})
	}

	return &mcp.CallToolResult{Content: textContent("expected list, stat, mkdir, rename, or delete"), IsError: true}, nil, nil
}

func directoryMode(value string) (os.FileMode, error) {
	mode, err := strconv.ParseUint(value, 8, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid directory mode %q: use an octal value such as 0755", value)
	}
	return os.FileMode(mode), nil
}

func boolArgDefault(args map[string]any, key string, defaultValue bool) bool {
	value, found := args[key].(bool)
	if !found {
		return defaultValue
	}
	return value
}

// Return a machine-readable tool error before opening a session or touching
// the filesystem. A suggestion is for review only, never an implicit retry.
func checkRemotePath(args map[string]any, key string, optional bool) *mcp.CallToolResult {
	p := stringArg(args, key)
	if p == "" && optional {
		return nil
	}
	err := sshmcp.ValidateRemotePath(p)
	if err == nil {
		return nil
	}
	payload := map[string]any{"error": "INVALID_REMOTE_PATH", "field": key, "received": p, "message": err.Error(), "operation_executed": false, "retryable": true}
	if strings.Contains(p, `\`) && !strings.HasPrefix(p, `\\`) && stringArg(args, "operation") != "delete" {
		suggestion := strings.ReplaceAll(p, `\`, "/")
		if sshmcp.ValidateRemotePath(suggestion) == nil {
			payload["suggested"] = suggestion
		}
	}
	data, _ := json.Marshal(payload)
	return &mcp.CallToolResult{Content: textContent(string(data)), IsError: true}
}
