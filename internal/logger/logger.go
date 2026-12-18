package logger

import (
	"github.com/cigar/sshmcp/internal/fileio"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// Config represents the logger configuration
type Config struct {
	Level  string // debug, info, warn, error
	Format string // json, console
	Output string // stdout, stderr, or file path
}

// NewLogger creates a new logger
func NewLogger(config Config) (*zerolog.Logger, error) {
	// 设置日志级别
	level, err := zerolog.ParseLevel(config.Level)
	if err != nil {
		level = zerolog.InfoLevel
	}
	zerolog.SetGlobalLevel(level)

	// 设置时间格式
	zerolog.TimeFieldFormat = zerolog.TimeFormatUnixMs

	// 设置输出
	var output io.Writer
	switch config.Output {
	case "stdout":
		output = os.Stdout
	case "stderr":
		output = os.Stderr
	default:
		// 输出到文件
		if err := os.MkdirAll(filepath.Dir(config.Output), 0755); err != nil {
			return nil, err
		}
		file, err := os.OpenFile(config.Output, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return nil, err
		}
		output = lockedLog{file}
	}

	// 设置格式
	if config.Format == "console" {
		output = zerolog.ConsoleWriter{Out: output}
	}

	logger := zerolog.New(output).With().Timestamp().Int("pid", os.Getpid()).Logger()

	return &logger, nil
}

// NewMCPLogger creates a logger safe for a stdio MCP server. stdout is reserved
// for newline-delimited JSON-RPC messages, so logs must use another destination.
func NewMCPLogger(config Config) (*zerolog.Logger, error) {
	config.Output = mcpSafeOutput(config.Output)
	return NewLogger(config)
}

func mcpSafeOutput(output string) string {
	if strings.EqualFold(strings.TrimSpace(output), "stdout") || strings.TrimSpace(output) == "" {
		return "stderr"
	}

	return output
}

// NewDefaultLogger creates a logger with default configuration
func NewDefaultLogger() *zerolog.Logger {
	return &log.Logger
}

// Serialize complete log records across independently launched IDE processes.
type lockedLog struct{ file *os.File }

func (l lockedLog) Write(b []byte) (int, error) {
	lock, err := fileio.Lock(l.file.Name()+".lock", 2*time.Second)
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	return l.file.Write(b)
}
