package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/cigar/sshmcp/internal/buildinfo"
	"github.com/cigar/sshmcp/internal/state"
	"github.com/cigar/sshmcp/pkg/mcp"
	"github.com/cigar/sshmcp/pkg/sshmcp"
	"github.com/rs/zerolog/log"
)

func main() {
	// 加载配置（自动发现配置文件）
	cfg, configPath, err := loadConfigWithPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load config: %v\n", err)
		os.Exit(1)
	}

	// 创建 logger
	logger, err := cfg.GetMCPLogger()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to create logger: %v\n", err)
		os.Exit(1)
	}

	log.Logger = *logger

	log.Info().
		Str("version", buildinfo.Version).
		Msg("Starting SSH MCP Server")

	stateStore, err := state.Open(cfg.State.DatabasePath)
	if err != nil {
		log.Fatal().Err(err).Str("database_path", cfg.State.DatabasePath).Msg("Failed to open state database")
	}
	defer stateStore.Close()
	stateStore.ConfigureHistory(cfg.State.HistoryLimit, cfg.State.HistoryDays, cfg.State.HistoryBytes, cfg.State.DisableHistory)

	// 创建会话管理器
	managerConfig := sshmcp.ManagerConfig{
		SudoPasswordEnv: cfg.SSH.SudoPasswordEnv, DefaultPort: cfg.SSH.DefaultPort, ConnectTimeout: cfg.SSH.Timeout, KeepAlive: cfg.SSH.KeepAliveInterval,
		KnownHosts: cfg.SSH.KnownHosts, Pins: cfg.SSH.Pins, JumpHosts: cfg.SSH.JumpHosts,
		LockBase: cfg.State.DatabasePath, TransferTimeout: cfg.SFTP.TransferTimeout, MaxFileSize: cfg.SFTP.MaxFileSize, ChunkSize: cfg.SFTP.ChunkSize,
		MaxSessions:        cfg.Session.MaxSessions,
		MaxSessionsPerHost: cfg.Session.MaxSessionsPerHost,
		SessionTimeout:     cfg.Session.SessionTimeout,
		IdleTimeout:        cfg.Session.IdleTimeout,
		CleanupInterval:    cfg.Session.CleanupInterval,
		Logger:             logger,
	}

	if cfg.SSH.HostKeyPolicy == "accept-new" {
		managerConfig.HostKeys = stateStore
	}
	sessionManager := sshmcp.NewSessionManager(managerConfig)
	defer sessionManager.Close()

	// 转换配置中的 hosts 为 sshmcp.HostConfig
	hostsConfig := make(map[string]sshmcp.HostConfig)
	for name, hostCfg := range cfg.Hosts {
		hostsConfig[name] = sshmcp.HostConfig{
			Host:           hostCfg.Host,
			Port:           hostCfg.Port,
			Username:       hostCfg.Username,
			Password:       hostCfg.Password,
			PrivateKeyPath: hostCfg.PrivateKeyPath,
			Description:    hostCfg.Description,
		}
	}

	// YAML hosts are imported once; shared SQLite state owns subsequent changes.
	hostManager, err := sshmcp.NewHostManagerWithStore(hostsConfig, configPath, logger, stateStore)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to initialize persistent host manager")
	}

	// 创建 MCP 服务器
	mcpServer, err := mcp.NewServerWithStore(sessionManager, hostManager, stateStore, logger)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to create MCP server")
	}

	// 设置信号处理
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)

	go func() {
		<-sigChan
		log.Info().Msg("Received shutdown signal")
		cancel()
	}()

	// 启动服务器
	log.Info().Msg("MCP server is running")
	// A stdio host can close stdin immediately after the last response.
	// SDK v1.2 wraps the server-closing sentinel, formatting EOF with %v.
	if err := mcpServer.Start(ctx); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) && err.Error() != "server is closing: EOF" {
		log.Fatal().Err(err).Msg("MCP server error")
	}

	log.Info().Msg("Server shutdown complete")
}
