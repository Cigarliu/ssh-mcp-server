package sshmcp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// CreateSSHClient creates an SSH client with the given parameters
func CreateSSHClient(host string, port int, username string, authConfig *AuthConfig, timeout time.Duration) (*ssh.Client, error) {
	return createSSHClient(context.Background(), host, port, username, authConfig, timeout)
}

func createSSHClient(parent context.Context, host string, port int, username string, authConfig *AuthConfig, timeout time.Duration) (*ssh.Client, error) {
	ctx := parent
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, timeout)
		defer cancel()
	}
	authMethods, err := authConfig.AuthMethod()
	if err != nil {
		return nil, fmt.Errorf("create auth method: %w", err)
	}

	verify, err := verifier(authConfig)
	if err != nil {
		return nil, err
	}
	config := &ssh.ClientConfig{
		User:            username,
		Auth:            authMethods,
		HostKeyCallback: verify,
		Timeout:         timeout,
		Config: ssh.Config{
			KeyExchanges: []string{
				"curve25519-sha256",
				"curve25519-sha256@libssh.org",
				"ecdh-sha2-nistp256",
				"ecdh-sha2-nistp384",
				"ecdh-sha2-nistp521",
				"diffie-hellman-group14-sha256",
				"diffie-hellman-group16-sha512",
			},
			Ciphers: []string{
				"chacha20-poly1305@openssh.com",
				"aes128-gcm@openssh.com",
				"aes256-gcm@openssh.com",
				"aes128-ctr",
				"aes192-ctr",
				"aes256-ctr",
			},
		},
	}

	addr := sshAddress(host, port)

	// A rejected host key precedes user authentication. Only retry this
	// precise negotiation failure, never authentication or the user command.
	var first *HostKeyError
	for {
		client, err := handshake(ctx, addr, authConfig, config)
		if err == nil {
			return client, nil
		}
		var rejected *HostKeyError
		if !errors.As(err, &rejected) || len(rejected.alternatives) == 0 {
			if first != nil {
				return nil, first
			}
			return nil, err
		}
		if first == nil {
			first = rejected
		}
		if config.HostKeyAlgorithms != nil && len(rejected.alternatives) >= len(config.HostKeyAlgorithms) {
			return nil, first
		}
		config.HostKeyAlgorithms = rejected.alternatives
	}
}

func handshake(ctx context.Context, addr string, auth *AuthConfig, config *ssh.ClientConfig) (*ssh.Client, error) {
	var conn net.Conn
	var err error
	if auth.Jump != nil {
		conn, err = auth.Jump.DialContext(ctx, "tcp", addr)
	} else {
		dialer := net.Dialer{KeepAlive: auth.KeepAlive}
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("dial SSH: %w", err)
	}
	// Jump-host channels need explicit close because they may ignore deadlines.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, config)
	if !stop() || ctx.Err() != nil {
		_ = conn.Close()
		return nil, ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("create SSH connection: %w", err)
	}
	return ssh.NewClient(sshConn, chans, reqs), nil
}

func sshAddress(host string, port int) string {
	return net.JoinHostPort(host, fmt.Sprintf("%d", port))
}

// AuthMethod creates SSH authentication methods based on the auth config
func (ac *AuthConfig) AuthMethod() ([]ssh.AuthMethod, error) {
	switch ac.Type {
	case AuthTypePassword:
		return []ssh.AuthMethod{ssh.Password(ac.Password)}, nil

	case AuthTypePrivateKey:
		return ac.createPrivateKeyAuth()

	case AuthTypeSSHAgent:
		return ac.createSSHAgentAuth()

	case AuthTypeKeyboard:
		return []ssh.AuthMethod{ssh.KeyboardInteractive(ac.keyboardChallenge)}, nil

	default:
		return nil, fmt.Errorf("unsupported auth type: %s", ac.Type)
	}
}

// createPrivateKeyAuth creates authentication using private key
func (ac *AuthConfig) createPrivateKeyAuth() ([]ssh.AuthMethod, error) {
	// 读取私钥文件
	var keyBytes []byte
	var err error

	// 检查是文件路径还是直接的内容
	keyPath := expandHome(ac.PrivateKey)
	if _, statErr := os.Stat(keyPath); statErr == nil {
		// 是文件路径
		keyBytes, err = os.ReadFile(keyPath)
		if err != nil {
			return nil, fmt.Errorf("read private key file: %w", err)
		}
	} else {
		// 是私钥内容
		keyBytes = []byte(ac.PrivateKey)
	}

	// 解析私钥
	var signer ssh.Signer
	if ac.Passphrase != "" {
		signer, err = ssh.ParsePrivateKeyWithPassphrase(keyBytes, []byte(ac.Passphrase))
	} else {
		signer, err = ssh.ParsePrivateKey(keyBytes)
	}
	if err != nil {
		return nil, fmt.Errorf("parse private key: %w", err)
	}

	return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
}

// createSSHAgentAuth creates authentication using SSH agent
func (ac *AuthConfig) createSSHAgentAuth() ([]ssh.AuthMethod, error) {
	// SSH Agent 认证暂时不支持，返回错误
	return nil, fmt.Errorf("SSH agent authentication is not yet implemented, please use password or private key authentication")
}

// keyboardChallenge handles keyboard-interactive authentication
func (ac *AuthConfig) keyboardChallenge(user, instruction string, questions []string, echos []bool) ([]string, error) {
	answers := make([]string, len(questions))
	for i := range answers {
		// 简化实现：使用密码作为所有问题的答案
		// 实际生产环境应该根据问题类型返回不同的答案
		answers[i] = ac.Password
	}
	return answers, nil
}

// TestConnection tests if an SSH connection is still alive
func TestConnection(client *ssh.Client) bool {
	if client == nil {
		return false
	}

	session, err := client.NewSession()
	if err != nil {
		return false
	}
	defer session.Close()

	// 执行一个简单的命令来测试连接
	err = session.Run("true")
	return err == nil
}

// SendKeepalive sends a keepalive request to keep the connection alive
func SendKeepalive(client *ssh.Client) error {
	if client == nil {
		return fmt.Errorf("nil client")
	}

	// 发送全局请求作为 keepalive
	_, _, err := client.SendRequest("keepalive@golang.org", true, nil)
	return err
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
