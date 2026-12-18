package mcp

import (
	"context"
	"testing"
	"time"

	"github.com/cigar/sshmcp/pkg/sshmcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewServer tests creating a new MCP server
func TestNewServer(t *testing.T) {
	logger := setupTestLogger()
	sessionManager := sshmcp.NewSessionManager(sshmcp.ManagerConfig{
		MaxSessions:     10,
		SessionTimeout:  5 * testMinute,
		IdleTimeout:     2 * testMinute,
		CleanupInterval: 10 * testSecond,
		Logger:          logger,
	})

	defer sessionManager.Close()

	hostManager := sshmcp.NewHostManager(map[string]sshmcp.HostConfig{}, "", logger)

	server, err := NewServer(sessionManager, hostManager, logger)
	assert.NoError(t, err)
	assert.NotNil(t, server)
	assert.NotNil(t, server.mcpServer)
	assert.NotNil(t, server.sessionManager)
	assert.NotNil(t, server.hostManager)
	assert.NotNil(t, server.logger)
}

// TestServer_RegisterTools tests that tools are registered
func TestServer_RegisterTools(t *testing.T) {
	logger := setupTestLogger()
	sessionManager := sshmcp.NewSessionManager(sshmcp.ManagerConfig{
		MaxSessions:     10,
		SessionTimeout:  5 * testMinute,
		IdleTimeout:     2 * testMinute,
		CleanupInterval: 10 * testSecond,
		Logger:          logger,
	})

	defer sessionManager.Close()

	hostManager := sshmcp.NewHostManager(map[string]sshmcp.HostConfig{}, "", logger)

	server, err := NewServer(sessionManager, hostManager, logger)
	require.NoError(t, err)
	require.NotNil(t, server)

	// 验证服务器已创建
	assert.NotNil(t, server.GetMCPServer())
}

// TestServer_Start tests starting the server
func TestServer_Start(t *testing.T) {
	logger := setupTestLogger()
	sessionManager := sshmcp.NewSessionManager(sshmcp.ManagerConfig{
		MaxSessions:     10,
		SessionTimeout:  5 * testMinute,
		IdleTimeout:     2 * testMinute,
		CleanupInterval: 10 * testSecond,
		Logger:          logger,
	})

	defer sessionManager.Close()

	hostManager := sshmcp.NewHostManager(map[string]sshmcp.HostConfig{}, "", logger)

	server, err := NewServer(sessionManager, hostManager, logger)
	require.NoError(t, err)
	require.NotNil(t, server)

	// Give every run its own transport. The SDK owns and closes the
	// transport, so using os.Stdin here breaks subsequent -count runs.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	serverSide, clientSide := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- server.GetMCPServer().Run(ctx, serverSide) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientSide, nil)
	require.NoError(t, err)
	listed, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, listed.Tools, 14)
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	require.ElementsMatch(t, []string{"connection_open", "connection_close", "connection_list", "connection_history", "ssh_exec", "terminal_open", "terminal_interact", "terminal_view", "terminal_close", "sftp_manage", "sftp_transfer", "remote_read", "remote_edit", "task_manage"}, names)
	require.NoError(t, session.Close())
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("MCP server did not stop")
	}
}

// TestTextContent helper tests
func TestTextContent(t *testing.T) {
	content := textContent("test message")
	assert.Len(t, content, 1)
	// Content is an interface, just verify it was created
	assert.NotNil(t, content[0])
}

// TestFormatResult helper tests
func TestFormatResult(t *testing.T) {
	content := formatResult("Hello %s", "World")
	assert.Len(t, content, 1)
	// Content is an interface, just verify it was created
	assert.NotNil(t, content[0])
}

// TestFormatError helper tests
func TestFormatError(t *testing.T) {
	err := assert.AnError
	content := formatError(err)
	assert.Len(t, content, 1)
	// Content is an interface, just verify it was created
	assert.NotNil(t, content[0])
}

func setupTestLogger() *zerolog.Logger {
	// Create a console writer that outputs to io.Discard to suppress test output
	output := zerolog.NewConsoleWriter()
	output.Out = &mcpTestWriter{}
	output.NoColor = true

	logger := zerolog.New(output).With().Timestamp().Logger()
	return &logger
}

// mcpTestWriter implements io.Writer for testing
type mcpTestWriter struct{}

func (w *mcpTestWriter) Write(p []byte) (n int, err error) {
	// Discard test output
	return len(p), nil
}

// Test constants
const (
	testSecond      = 1
	testMillisecond = 1_000_000
	testMinute      = 60 * testSecond
)

func init() {
	// 注册 testTextContent 类型以便测试
	// 注意：这只是用于测试，实际使用中 Content 是接口
}
