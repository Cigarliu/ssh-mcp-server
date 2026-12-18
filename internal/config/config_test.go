package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConfigWithPathGeneratesDefaultInHome(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("HOME", tempDir)
	t.Setenv("USERPROFILE", tempDir)
	t.Chdir(t.TempDir())

	cfg, usedPath, err := LoadConfigWithPath("")
	if err != nil {
		t.Fatalf("LoadConfigWithPath failed: %v", err)
	}

	expectedPath := filepath.Join(tempDir, ".sshmcp", "config.yaml")
	if usedPath != expectedPath {
		t.Fatalf("used path = %q, want %q", usedPath, expectedPath)
	}
	if _, err := os.Stat(expectedPath); err != nil {
		t.Fatalf("generated config was not written: %v", err)
	}
	if cfg.Logging.Output != "stderr" {
		t.Fatalf("logging output = %q, want stderr", cfg.Logging.Output)
	}
}

func TestLoadConfigWithPathGeneratesExplicitMissingConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "nested", ".sshmcp.yaml")

	cfg, usedPath, err := LoadConfigWithPath(configPath)
	if err != nil {
		t.Fatalf("LoadConfigWithPath failed: %v", err)
	}

	expectedPath, err := filepath.Abs(configPath)
	if err != nil {
		t.Fatalf("resolve expected path: %v", err)
	}
	if usedPath != expectedPath {
		t.Fatalf("used path = %q, want %q", usedPath, expectedPath)
	}
	if _, err := os.Stat(expectedPath); err != nil {
		t.Fatalf("generated explicit config was not written: %v", err)
	}
	if cfg.State.DatabasePath == "" {
		t.Fatal("state database path was not initialized")
	}
}

func TestLoadConfigWithPathKeepsExistingConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	content := []byte(`logging:
  output: stderr
`)
	if err := os.WriteFile(configPath, content, 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	_, usedPath, err := LoadConfigWithPath(configPath)
	if err != nil {
		t.Fatalf("LoadConfigWithPath failed: %v", err)
	}

	if usedPath != configPath {
		t.Fatalf("used path = %q, want %q", usedPath, configPath)
	}
	after, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if string(after) != string(content) {
		t.Fatal("existing config was overwritten")
	}
}

func TestV2SSHSettings(t *testing.T) {
	f := filepath.Join(t.TempDir(), "settings.yaml")
	e := os.WriteFile(f, []byte(`ssh:
  timeout: 7s
  pins:
    "127.0.0.1:2022": "SHA256:TestOnly"
  sudo_password_env:
    demo: MY_SUDO_TEST
  jump_hosts:
    demo: via
state:
  history_limit: 10
`), 0600)
	if e != nil {
		t.Fatal(e)
	}
	v, e := LoadConfig(f)
	if e != nil {
		t.Fatal(e)
	}
	if v.SSH.Pins["127.0.0.1:2022"] != "SHA256:TestOnly" || v.SSH.SudoPasswordEnv["demo"] != "MY_SUDO_TEST" || v.SSH.JumpHosts["demo"] != "via" || v.State.HistoryLimit != 10 {
		t.Fatalf("invalid settings: %v", v.SSH.Pins)
	}
}

func TestHostKeyPolicy(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"ssh: {}", "accept-new"},
		{"ssh: {host_key_policy: strict}", "strict"},
		{"ssh: {host_key_policy: accept-new}", "accept-new"},
		{"ssh: {host_key_policy: off}", ""},
		{"ssh: {host_key_policy: trust-all}", ""},
		{"ssh: {pins: {'example.org:22': ''}}", ""},
	} {
		config := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(config, []byte(tc.input), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(config)
		if tc.want == "" {
			if err == nil {
				t.Errorf("should reject %s", tc.input)
			}
		} else if err != nil || cfg.SSH.HostKeyPolicy != tc.want {
			t.Errorf("unexpected policy for %s: %v", tc.input, err)
		}
	}
}
