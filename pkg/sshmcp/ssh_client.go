package sshmcp

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// CreateSSHClient creates an SSH client with the given parameters
func CreateSSHClient(host string, port int, username string, authConfig *AuthConfig, timeout time.Duration) (*ssh.Client, error) {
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

	// 建立TCP连接（手动建立以便设置 keepalive）
	var conn net.Conn
	if authConfig.Jump != nil {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		conn, err = authConfig.Jump.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = net.DialTimeout("tcp", addr, timeout)
	}
	if err != nil {
		return nil, fmt.Errorf("dial TCP server %s: %w", addr, err)
	}

	// 启用 TCP Keepalive（层 1 保活）
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		tcpConn.SetKeepAlive(true)
		if authConfig.KeepAlive > 0 {
			_ = tcpConn.SetKeepAlivePeriod(authConfig.KeepAlive)
		}
	}

	// 在 TCP 连接上建立 SSH 连接
	if timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(timeout))
	}
	// Direct-tcpip channels may not support socket deadlines.
	var timer *time.Timer
	if timeout > 0 {
		timer = time.AfterFunc(timeout, func() { conn.Close() })
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, config)
	if timer != nil {
		timer.Stop()
	}
	if timeout > 0 {
		_ = conn.SetDeadline(time.Time{})
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("create SSH connection: %w", err)
	}

	client := ssh.NewClient(sshConn, chans, reqs)

	return client, nil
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

// Trust is selected by local configuration only, never by tool arguments.
func verifier(ac *AuthConfig) (ssh.HostKeyCallback, error) {
	if ac.HostPin != "" {
		return func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if ssh.FingerprintSHA256(k) != ac.HostPin {
				return fmt.Errorf("HOST_KEY_MISMATCH: pinned host fingerprint changed")
			}
			return nil
		}, nil
	}
	name := ac.KnownHosts
	if name == "" {
		name = os.Getenv("SSHMCP_KNOWN_HOSTS")
	}
	if name == "" {
		name = "~/.ssh/known_hosts"
	}
	verify, err := knownhosts.New(expandHome(name))
	if err != nil {
		return nil, fmt.Errorf("HOST_KEY_UNAVAILABLE: configure a readable ssh.known_hosts or trusted fingerprint")
	}
	return func(host string, addr net.Addr, k ssh.PublicKey) error {
		if e := verify(host, addr, k); e != nil {
			if ke, ok := e.(*knownhosts.KeyError); ok && len(ke.Want) == 0 {
				return fmt.Errorf("HOST_KEY_UNKNOWN: verify %s independently and add it to known_hosts", ssh.FingerprintSHA256(k))
			}
			return fmt.Errorf("HOST_KEY_MISMATCH: verify the host identity outside the agent")
		}
		return nil
	}, nil
}
