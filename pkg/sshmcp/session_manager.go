package sshmcp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// ManagerConfig represents the session manager configuration
type ManagerConfig struct {
	HostKeys                                   HostKeyStore
	SudoPasswordEnv                            map[string]string
	DefaultPort                                int
	ConnectTimeout, KeepAlive, TransferTimeout time.Duration
	MaxFileSize, ChunkSize                     int64
	LockBase, KnownHosts                       string
	Pins, JumpHosts                            map[string]string
	// 会话限制
	MaxSessions        int
	MaxSessionsPerHost int

	// 超时配置
	SessionTimeout time.Duration
	IdleTimeout    time.Duration

	// 清理配置
	CleanupInterval time.Duration

	// 日志
	Logger *zerolog.Logger
}

// DefaultManagerConfig returns the default manager configuration
func DefaultManagerConfig(logger *zerolog.Logger) ManagerConfig {
	return ManagerConfig{
		MaxSessions:        100,
		MaxSessionsPerHost: 30,
		SessionTimeout:     30 * time.Minute,
		IdleTimeout:        10 * time.Minute,
		CleanupInterval:    1 * time.Minute,
		Logger:             logger,
	}
}

// SessionManager manages SSH sessions
type SessionManager struct {
	// 会话存储（并发安全）
	sessions  sync.Map // map[string]*Session
	admission sync.Mutex
	pending   map[string]string // opening alias -> host

	// 配置
	config ManagerConfig

	// 清理
	done chan struct{}
	wg   sync.WaitGroup
}

// NewSessionManager creates a new session manager
func NewSessionManager(config ManagerConfig) *SessionManager {
	if config.ConnectTimeout <= 0 {
		config.ConnectTimeout = 30 * time.Second
	}
	if config.CleanupInterval <= 0 {
		config.CleanupInterval = time.Minute
	}
	if config.DefaultPort == 0 {
		config.DefaultPort = 22
	}
	sm := &SessionManager{
		pending: make(map[string]string),
		config:  config,
		done:    make(chan struct{}),
	}

	// 启动定期清理 goroutine
	sm.wg.Add(1)
	go sm.cleanupLoop()

	return sm
}

func (sm *SessionManager) DefaultPort() int { return sm.config.DefaultPort }

func (sm *SessionManager) JumpHost(id string) string { return sm.config.JumpHosts[id] }

// CreateSession creates a new SSH session
func (sm *SessionManager) CreateSession(host string, port int, username string, authConfig *AuthConfig, alias string) (*Session, error) {
	return sm.CreateSessionWithCommit(host, port, username, authConfig, alias, nil)
}

// Reserve an alias and capacity without blocking other dials. Both the live
// map and pending map are checked under the same admission lock.
func (sm *SessionManager) reserve(host, alias string) (string, error) {
	sm.admission.Lock()
	defer sm.admission.Unlock()
	select {
	case <-sm.done:
		return "", fmt.Errorf("session manager closed")
	default:
	}
	if sm.CountSessions()+len(sm.pending) >= sm.config.MaxSessions {
		return "", fmt.Errorf("maximum sessions limit reached: %d", sm.config.MaxSessions)
	}
	count := sm.CountSessionsForHost(host)
	for _, h := range sm.pending {
		if h == host {
			count++
		}
	}
	if count >= sm.config.MaxSessionsPerHost {
		return "", fmt.Errorf("maximum sessions per host limit reached: %d", sm.config.MaxSessionsPerHost)
	}
	if alias == "" {
		for i := 1; ; i++ {
			candidate := fmt.Sprintf("s%d", i)
			if _, busy := sm.pending[candidate]; !busy && !sm.AliasExists(candidate) {
				alias = candidate
				break
			}
		}
	}
	if _, busy := sm.pending[alias]; busy {
		return "", fmt.Errorf("connection_id %q is opening", alias)
	}
	sm.pending[alias] = host
	return alias, nil
}

// CreateSessionWithCommit makes a session visible only after authentication,
// and durable profile registration have all succeeded.
func (sm *SessionManager) CreateSessionWithCommit(host string, port int, username string, authConfig *AuthConfig, alias string, commit func() error) (*Session, error) {
	return sm.OpenSession(context.Background(), host, port, username, authConfig, alias, commit)
}

// OpenSession observes the requesting client's cancellation during the SSH handshake.
func (sm *SessionManager) OpenSession(ctx context.Context, host string, port int, username string, authConfig *AuthConfig, alias string, commit func() error) (*Session, error) {
	alias, err := sm.reserve(host, alias)
	if err != nil {
		return nil, err
	}
	pending := true
	defer func() {
		if pending {
			sm.admission.Lock()
			delete(sm.pending, alias)
			sm.admission.Unlock()
		}
	}()
	if current, healthy, err := sm.GetSessionByAliasWithHealthCheck(alias); err == nil {
		if healthy {
			return nil, fmt.Errorf("alias %q is already in use by an active session", alias)
		}
		if err := sm.RemoveSession(current.ID); err != nil {
			return nil, err
		}
	}
	sessionID := uuid.New().String()

	opts := *authConfig
	if key := sm.config.SudoPasswordEnv[alias]; key != "" {
		if commit != nil {
			return nil, fmt.Errorf("privileged IDs require an existing, locally provisioned profile")
		}
		opts.SudoPassword = os.Getenv(key)
		if strings.ContainsAny(opts.SudoPassword, "\n\r") {
			return nil, fmt.Errorf("invalid managed sudo credential")
		}
	}
	opts.KnownHosts = sm.config.KnownHosts
	opts.HostKeys = sm.config.HostKeys
	opts.KeepAlive = sm.config.KeepAlive
	address := net.JoinHostPort(host, fmt.Sprint(port))
	opts.HostPin = sm.config.Pins[strings.ToLower(address)]
	if opts.HostPin == "" {
		opts.HostPin = sm.config.Pins[hostEndpoint(address)]
	}
	client, err := createSSHClient(ctx, host, port, username, &opts, sm.config.ConnectTimeout)
	if err != nil {
		var rejected *HostKeyError
		if errors.As(err, &rejected) && sm.config.Logger != nil {
			sm.config.Logger.Warn().Str("connection_id", alias).Str("reason", rejected.Code).Msg("SSH identity check blocked")
		}
		return nil, fmt.Errorf("create SSH client: %w", err)
	}
	// SFTP is acquired lazily. A shell-only device is a valid SSH endpoint.
	// 创建会话配置
	config := &SessionConfig{
		Timeout:           sm.config.ConnectTimeout,
		KeepAliveInterval: sm.config.KeepAlive,
		CommandTimeout:    30 * time.Second,
		MaxRetries:        3,
		MaxIdleTime:       sm.config.IdleTimeout,
		AutoReconnect:     false,
	}

	session := &Session{
		ID:         sessionID,
		Alias:      alias,
		Host:       host,
		Port:       port,
		Username:   username,
		State:      SessionStateActive,
		SSHClient:  client,
		policy:     sm.config,
		CreatedAt:  time.Now(),
		LastUsedAt: time.Now(),
		ExpiresAt:  time.Now().Add(sm.config.SessionTimeout),
		Config:     config,
		AuthConfig: &AuthConfig{SudoPassword: opts.SudoPassword}, // 保存认证配置（包含sudo密码）
	}

	lease, err := sm.announce(alias)
	if err != nil {
		client.Close()
		return nil, err
	}
	session.activity = lease
	defer func() {
		if pending && lease != nil {
			lease.Close()
		}
	}()
	if commit != nil {
		if err := commit(); err != nil {
			client.Close()
			return nil, err
		}
	}
	sm.admission.Lock()
	select {
	case <-sm.done:
		sm.admission.Unlock()
		client.Close()
		return nil, fmt.Errorf("session manager closed")
	default:
		sm.sessions.Store(sessionID, session)
		delete(sm.pending, alias)
		pending = false
	}
	sm.admission.Unlock()

	sm.config.Logger.Info().
		Str("session_id", sessionID).
		Str("alias", alias).
		Str("host", host).
		Int("port", port).
		Str("username", username).
		Msg("Created new SSH session")

	// Drop a dead transport. Reopen on the NEXT request only.
	go func() { _ = client.Wait(); _ = sm.RemoveSession(sessionID) }()
	return session, nil
}

// GetSession retrieves a session by ID
func (sm *SessionManager) GetSession(sessionID string) (*Session, error) {
	val, ok := sm.sessions.Load(sessionID)
	if !ok {
		return nil, fmt.Errorf("session not found: %s", sessionID)
	}

	session := val.(*Session)
	session.mu.Lock()
	defer session.mu.Unlock()

	// 检查会话是否已关闭
	if session.State == SessionStateClosed {
		return nil, fmt.Errorf("session is closed: %s", sessionID)
	}

	// 更新最后使用时间
	session.LastUsedAt = time.Now()

	return session, nil
}

// RemoveSession removes and closes a session
func (sm *SessionManager) RemoveSession(sessionID string) error {
	return sm.removeSession(sessionID, time.Time{})
}

func (sm *SessionManager) removeSession(sessionID string, cleanupAt time.Time) error {
	val, ok := sm.sessions.Load(sessionID)
	if !ok {
		return fmt.Errorf("session not found: %s", sessionID)
	}

	session := val.(*Session)
	session.mu.Lock()
	if session.State == SessionStateClosed || (!cleanupAt.IsZero() && (session.inFlight > 0 || (cleanupAt.Sub(session.LastUsedAt) <= sm.config.IdleTimeout && !cleanupAt.After(session.ExpiresAt)))) {
		session.mu.Unlock()
		return nil
	}
	session.State = SessionStateClosed
	sm.sessions.Delete(sessionID)
	session.mu.Unlock()

	if session.activity != nil {
		_ = session.activity.Close()
	}
	for _, f := range session.forwards {
		f.stop()
	}
	// 关闭 SFTP 客户端
	if session.SFTPClient != nil {
		if err := session.SFTPClient.Close(); err != nil {
			sm.config.Logger.Error().
				Str("session_id", sessionID).
				Err(err).
				Msg("Failed to close SFTP client")
		}
	}

	// 关闭 Shell 会话
	if session.ShellSession != nil {
		if err := session.ShellSession.Close(); err != nil {
			sm.config.Logger.Error().
				Str("session_id", sessionID).
				Err(err).
				Msg("Failed to close shell session")
		}
	}

	// 关闭 SSH 连接
	if session.SSHClient != nil {
		if err := session.SSHClient.Close(); err != nil {
			sm.config.Logger.Error().
				Str("session_id", sessionID).
				Err(err).
				Msg("Failed to close SSH client")
		}
	}

	sm.config.Logger.Info().
		Str("session_id", sessionID).
		Str("host", session.Host).
		Msg("Removed SSH session")

	return nil
}

// ListSessions returns all active sessions
func (sm *SessionManager) ListSessions() []*Session {
	var sessions []*Session

	sm.sessions.Range(func(key, value interface{}) bool {
		session := value.(*Session)
		session.mu.RLock()
		defer session.mu.RUnlock()

		if session.State != SessionStateClosed {
			sessions = append(sessions, session)
		}
		return true
	})

	return sessions
}

// CountSessions returns the total number of sessions
func (sm *SessionManager) CountSessions() int {
	count := 0
	sm.sessions.Range(func(key, value interface{}) bool {
		session := value.(*Session)
		session.mu.RLock()
		defer session.mu.RUnlock()

		if session.State != SessionStateClosed {
			count++
		}
		return true
	})
	return count
}

// CountSessionsForHost returns the number of sessions for a specific host
func (sm *SessionManager) CountSessionsForHost(host string) int {
	count := 0
	sm.sessions.Range(func(key, value interface{}) bool {
		session := value.(*Session)
		session.mu.RLock()
		defer session.mu.RUnlock()

		if session.State != SessionStateClosed && session.Host == host {
			count++
		}
		return true
	})
	return count
}

// cleanupLoop runs the periodic cleanup loop
func (sm *SessionManager) cleanupLoop() {
	defer sm.wg.Done()

	ticker := time.NewTicker(sm.config.CleanupInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			sm.cleanupExpiredSessions()
		case <-sm.done:
			return
		}
	}
}

// cleanupExpiredSessions removes expired and idle sessions
func (sm *SessionManager) cleanupExpiredSessions() {
	now := time.Now()

	sm.sessions.Range(func(key, value interface{}) bool {
		sessionID := key.(string)
		session := value.(*Session)

		session.mu.RLock()
		busy := session.inFlight > 0
		idle := now.Sub(session.LastUsedAt) > sm.config.IdleTimeout
		expired := now.After(session.ExpiresAt)
		session.mu.RUnlock()

		if !busy && (idle || expired) {
			sm.config.Logger.Info().
				Str("session_id", sessionID).
				Str("host", session.Host).
				Bool("idle", idle).
				Bool("expired", expired).
				Msg("Cleaning up session")

			sm.removeSession(sessionID, now)
		}

		return true
	})
}

// Close closes the session manager and all sessions
func (sm *SessionManager) Close() {
	sm.admission.Lock()
	select {
	case <-sm.done:
		sm.admission.Unlock()
		return
	default:
		close(sm.done)
	}
	sm.admission.Unlock()
	sm.wg.Wait()

	// 关闭所有会话
	sm.sessions.Range(func(key, value interface{}) bool {
		sessionID := key.(string)
		sm.RemoveSession(sessionID)
		return true
	})

	sm.config.Logger.Info().Msg("Session manager closed")
}

// AliasExists checks if an alias already exists
func (sm *SessionManager) AliasExists(alias string) bool {
	if alias == "" {
		return false
	}

	exists := false
	sm.sessions.Range(func(key, value interface{}) bool {
		session := value.(*Session)
		session.mu.RLock()
		defer session.mu.RUnlock()

		if session.Alias == alias && session.State != SessionStateClosed {
			exists = true
			return false
		}
		return true
	})

	return exists
}

// GetSessionByAlias retrieves a session by alias
func (sm *SessionManager) GetSessionByAlias(alias string) (*Session, error) {
	if alias == "" {
		return nil, fmt.Errorf("alias cannot be empty")
	}

	var result *Session
	sm.sessions.Range(func(key, value interface{}) bool {
		session := value.(*Session)
		session.mu.RLock()
		defer session.mu.RUnlock()

		if session.Alias == alias && session.State != SessionStateClosed {
			result = session
			return false
		}
		return true
	})

	if result == nil {
		return nil, fmt.Errorf("session not found with alias: %s", alias)
	}

	// 更新最后使用时间
	result.mu.Lock()
	if result.State == SessionStateClosed {
		result.mu.Unlock()
		return nil, fmt.Errorf("session closed")
	}
	result.LastUsedAt = time.Now()
	result.mu.Unlock()

	return result, nil
}

// GetSessionByIDOrAlias retrieves a session by ID or alias
func (sm *SessionManager) GetSessionByIDOrAlias(idOrAlias string) (*Session, error) {
	// 先尝试按 ID 查找
	if session, err := sm.GetSession(idOrAlias); err == nil {
		return session, nil
	}

	// 再尝试按 alias 查找
	return sm.GetSessionByAlias(idOrAlias)
}

// GenerateUniqueAlias generates a unique short alias
func (sm *SessionManager) GenerateUniqueAlias(base string) string {
	// 如果没有提供基础别名，使用 "s1" 作为起始
	if base == "" {
		base = "s"
	}

	// 尝试 s1, s2, s3, ... 格式
	for i := 1; i <= 1000; i++ {
		candidate := fmt.Sprintf("%s%d", base, i)
		if !sm.AliasExists(candidate) {
			return candidate
		}
	}

	// 如果还是冲突（极端情况），使用 UUID 前缀
	return fmt.Sprintf("s-%s", uuid.New().String()[:8])
}

// IsSessionHealthy checks if a session is still healthy (connected and responsive)
func (sm *SessionManager) IsSessionHealthy(session *Session) bool {
	session.mu.RLock()
	defer session.mu.RUnlock()

	// 检查会话状态
	if session.State == SessionStateClosed {
		return false
	}

	// 检查 SSH 客户端是否存在
	if session.SSHClient == nil {
		return false
	}

	// 尝试创建一个新的 session 来测试连接
	// 这是一个轻量级的健康检查
	testSession, err := session.SSHClient.NewSession()
	if err != nil {
		sm.config.Logger.Debug().
			Str("session_id", session.ID).
			Str("alias", session.Alias).
			Err(err).
			Msg("Session health check failed: cannot create new session")
		return false
	}
	testSession.Close()

	return true
}

// GetSessionByAliasWithHealthCheck retrieves a session by alias and checks its health
func (sm *SessionManager) GetSessionByAliasWithHealthCheck(alias string) (*Session, bool, error) {
	if alias == "" {
		return nil, false, fmt.Errorf("alias cannot be empty")
	}

	var result *Session
	sm.sessions.Range(func(key, value interface{}) bool {
		session := value.(*Session)
		session.mu.RLock()
		defer session.mu.RUnlock()

		if session.Alias == alias && session.State != SessionStateClosed {
			result = session
			return false
		}
		return true
	})

	if result == nil {
		return nil, false, fmt.Errorf("session not found with alias: %s", alias)
	}

	// 检查会话健康状态
	isHealthy := sm.IsSessionHealthy(result)

	return result, isHealthy, nil
}
