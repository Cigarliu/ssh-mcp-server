package mcp

import (
	"context"
	"fmt"

	"github.com/cigar/sshmcp/internal/buildinfo"
	"github.com/cigar/sshmcp/internal/state"
	"github.com/cigar/sshmcp/pkg/serialmcp"
	"github.com/cigar/sshmcp/pkg/sshmcp"
	"github.com/cigar/sshmcp/pkg/terminal"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
)

// Server wraps the MCP server
type Server struct {
	mcpServer      *mcp.Server
	sessionManager *sshmcp.SessionManager
	hostManager    *sshmcp.HostManager
	serialManager  *serialmcp.Manager
	terminals      *terminal.Registry
	logger         *zerolog.Logger
	stateStore     *state.Store
}

// NewServer creates a new MCP server
func NewServer(sessionManager *sshmcp.SessionManager, hostManager *sshmcp.HostManager, logger *zerolog.Logger) (*Server, error) {
	return NewServerWithStore(sessionManager, hostManager, nil, logger)
}

// NewServerWithStore creates a server backed by a shared state store.
func NewServerWithStore(sessionManager *sshmcp.SessionManager, hostManager *sshmcp.HostManager, stateStore *state.Store, logger *zerolog.Logger) (*Server, error) {
	mcpServer := mcp.NewServer(&mcp.Implementation{
		Name:    "ssh-mcp-server",
		Version: buildinfo.Version,
	}, &mcp.ServerOptions{
		Instructions: toolInstructions(),
	})

	s := &Server{
		mcpServer:      mcpServer,
		sessionManager: sessionManager,
		hostManager:    hostManager,
		serialManager:  serialmcp.NewManager(),
		terminals:      terminal.NewRegistry(),
		logger:         logger,
		stateStore:     stateStore,
	}

	s.registerTools()

	return s, nil
}

func toolInstructions() string {
	return "Use saved connection_id directly. On retryable=false report the result and stop for that target. Do not probe other hosts, search local files, or change client settings to recover. SSH tools reopen on demand. POSIX remote paths require / even on Windows. Use ssh_exec for independent commands. For authorized elevation use sudo=true and plain command, never type sudo or a password. Do not retry uncertain outcomes. Prefer remote_read for text and remote_edit for targeted changes. Inspect changes before overwrites and deletions. Terminals are process-local. Use task_manage for durable jobs."
}

// registerTools registers all SSH MCP tools
func (s *Server) registerTools() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{Name: "remote_read", Description: "Prefer over shell cat/grep for POSIX text files. Read UTF-8 or BOM UTF-16 by line, or filter literal matches. Save revision for remote_edit.", InputSchema: readSchema()}, s.handleRead)
	mcp.AddTool(s.mcpServer, &mcp.Tool{Name: "remote_edit", Description: "Apply exact edits in order, preview or restore a backup. Require a fresh revision. Re-read on conflict.", InputSchema: editSchema()}, s.handleEdit)
	mcp.AddTool(s.mcpServer, &mcp.Tool{Name: "task_manage", Description: "Manage a background job on its saved SSH account. Read from next_offset. Cancel requests termination. Forget removes finished job logs.", InputSchema: taskSchema()}, s.handleTask)
	mcp.AddTool(s.mcpServer, &mcp.Tool{Name: "connection_open", Description: "Register SSH (persisted only after success), probe a saved profile, open serial, or forward a service. SSH tools reopen saved IDs automatically. Respect retryable=false and stop for that target.", InputSchema: connectionOpenSchema(), OutputSchema: connectionOpenOutputSchema()}, s.handleConnectionOpen)
	mcp.AddTool(s.mcpServer, &mcp.Tool{Name: "connection_close", Description: "Close an active SSH or serial connection by connection_id and close any terminal attached to it. Closing does not delete a saved SSH profile or its durable history.", InputSchema: connectionCloseSchema(), OutputSchema: connectionCloseOutputSchema()}, s.handleConnectionClose)
	mcp.AddTool(s.mcpServer, &mcp.Tool{Name: "connection_list", Description: "Discover active connections, saved SSH connection IDs with descriptions, and locally available serial ports. Use it when no suitable ID is known. Saved SSH targets, usernames, credentials, and key paths are never returned.", InputSchema: connectionListSchema(), OutputSchema: connectionListOutputSchema()}, s.handleConnectionList)
	mcp.AddTool(s.mcpServer, &mcp.Tool{Name: "connection_history", Description: "Read durable ssh_exec and terminal_interact history for a saved SSH connection_id. Use it to recover prior work across MCP instances. Results contain the stable ID and description, never the stored target or credentials.", InputSchema: connectionHistorySchema(), OutputSchema: connectionHistoryOutputSchema()}, s.handleConnectionHistory)
	mcp.AddTool(s.mcpServer, &mcp.Tool{Name: "terminal_open", Description: "Create or return the process-local terminal_id for an saved SSH or open serial connection. Use shell for command-line interaction and tui only for SSH full-screen programs. Reuse the returned terminal_id; close it before changing profiles. Serial supports shell only.", InputSchema: terminalOpenSchema(), OutputSchema: terminalOpenOutputSchema()}, s.handleTerminalOpen)
	mcp.AddTool(s.mcpServer, &mcp.Tool{Name: "terminal_interact", Description: "Send input and read a terminal stream atomically. Reuse terminal_id, normally use input_mode=line and wait=quiet, and use wait=until only with a known literal. Branch on state and stop_reason: continue from next_offset after limit_reached, inspect returned data after timeout, and do not blindly resend input.", InputSchema: terminalInteractSchema(), OutputSchema: terminalInteractOutputSchema()}, s.handleTerminalInteract)
	mcp.AddTool(s.mcpServer, &mcp.Tool{Name: "terminal_view", Description: "Read the projected screen of a terminal opened with profile=tui. Use it only when terminal_open returned screen=true; use terminal_interact for normal shell or serial output.", InputSchema: terminalViewSchema(), OutputSchema: terminalViewOutputSchema()}, s.handleTerminalView)
	mcp.AddTool(s.mcpServer, &mcp.Tool{Name: "terminal_close", Description: "Close a process-local terminal_id. The SSH connection remains open for ssh_exec; closing a serial terminal also releases its serial port.", InputSchema: terminalCloseSchema(), OutputSchema: terminalCloseOutputSchema()}, s.handleTerminalClose)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "ssh_exec",
		Description: "Execute a plain command on a saved SSH connection. Set sudo=true for authorized elevation (including when asked to run sudo). If elevation is conditional, try a plain read first. A missing SFTP subsystem does not imply permission denied. Never include sudo, a password or a password pipe. Stop on SUDO_UNAVAILABLE. Use background=true for long nonprivileged jobs.",
		InputSchema: sshExecSchema(), OutputSchema: sshExecOutputSchema(),
	}, s.handleSSHExec)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "sftp_transfer",
		Description: "Upload, download or sync a local directory to remote. Sync dry_run previews. Set overwrite=true only to authorize updates and delete_extra only with a reviewed plan_revision.",
		InputSchema: sftpTransferSchema(),
	}, s.handleSFTPTransfer)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "sftp_manage",
		Description: "List, stat, mkdir, rename without overwrite, or delete remote paths. Delete is irreversible. Verify path and explicit subtree intent.",
		InputSchema: sftpManageSchema(),
	}, s.handleSFTPManage)
}

// Start starts the MCP server
func (s *Server) Start(ctx context.Context) error {
	s.logger.Info().Msg("Starting MCP server")

	// 使用 stdio transport - 使用正确的 API
	return s.mcpServer.Run(ctx, &mcp.StdioTransport{})
}

// GetMCPServer returns the underlying MCP server
func (s *Server) GetMCPServer() *mcp.Server {
	return s.mcpServer
}

// Helper function to create text content
func textContent(text string) []mcp.Content {
	return []mcp.Content{&mcp.TextContent{Text: text}}
}

func formatResult(format string, args ...interface{}) []mcp.Content {
	return textContent(fmt.Sprintf(format, args...))
}

func formatError(err error) []mcp.Content {
	return textContent(fmt.Sprintf("Error: %v", err))
}
