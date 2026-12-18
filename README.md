<p align="center">
  <img src="docs/ssh-mcp.svg" width="100%" alt="SSH MCP — Shell, SFTP and serial tools for the Model Context Protocol">
</p>

<p align="center">
  <strong>SSH MCP gives coding agents a remote shell, a file editor and a serial console.</strong><br>
  Run one binary locally. Share profiles across IDEs and follow remote jobs after reconnecting.
</p>

<p align="center">
  <a href="https://github.com/Cigarliu/ssh-mcp-server/releases/tag/v2.0.0-rc.2"><strong>Get 2.0 RC2</strong></a> &nbsp; · &nbsp;
  <a href="#quick-start">Setup</a> &nbsp; · &nbsp;
  <a href="#tool-guide">Tools</a> &nbsp; · &nbsp;
  <a href="README.zh-CN.md"><strong>简体中文</strong></a>
</p>

## Two IDEs, one config file

> On `lab`, change `timeout` from 30 to 45 in `/opt/app/config.ini`. Show me the diff before writing.

```diff
@@ line 2 @@
-timeout=30
+timeout=45
```

Another IDE changes the port while you review the diff. **SSH MCP rejects the stale edit** with `VERSION_CONFLICT`. Your agent can read the latest file, keep the new port and preview the timeout change again.

## Quick start

### 1. Download the binary

Choose the machine **running your IDE**, even if the SSH target runs a different OS. Extract `sshmcp` or `sshmcp.exe` to a permanent location. The remote host needs no MCP installation.

| Platform | x64 · AMD64 | ARM64 |
| --- | --- | --- |
| **Windows** | [x64 · ZIP](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/sshmcp_2.0.0-rc.2_windows_amd64.zip) | [ARM64 · ZIP](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/sshmcp_2.0.0-rc.2_windows_arm64.zip) |
| **macOS** | [Intel · tar.gz](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/sshmcp_2.0.0-rc.2_darwin_amd64.tar.gz) | [Apple silicon · tar.gz](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/sshmcp_2.0.0-rc.2_darwin_arm64.tar.gz) |
| **Linux** | [x64 · tar.gz](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/sshmcp_2.0.0-rc.2_linux_amd64.tar.gz) | [ARM64 · tar.gz](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/sshmcp_2.0.0-rc.2_linux_arm64.tar.gz) |

[SHA256SUMS](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/SHA256SUMS) · [All releases](https://github.com/Cigarliu/ssh-mcp-server/releases) · [1.0.6 docs](https://github.com/Cigarliu/ssh-mcp-server/tree/v1.0.6)

**Upgrading from 1.x or RC1?** Stop every old instance, back up `~/.sshmcp` and any custom state database, then switch all IDEs together. This guide covers **2.0 RC2**, a pre-release.

### 2. Save a host locally

**First connection** — RC2 defaults to `accept-new`. SSH MCP automatically records the first key for an unknown host and port in the local state database. An attacker on that first connection could be trusted. On untrusted networks, set `ssh.host_key_policy` to `strict` and provision verified keys or pins before connecting.

Save the following in `~/.sshmcp/config.yaml` (`%USERPROFILE%\.sshmcp\config.yaml` on Windows). Replace the sample host, user and key path. Use an account with only the permissions you need.

```yaml
hosts:
  lab:
    host: lab.example.org
    port: 22
    username: deploy
    private_key_path: ~/.ssh/id_ed25519
    description: Linux test host
```

`lab` is the name your agent will use. Keep private keys and passwords out of chat. If you already have a `hosts` map, add `lab` to it. [Full configuration example](config.example.yaml)

### 3. Connect your IDE

Choose one **stdio** configuration. Replace both absolute paths and merge the entry into your existing settings. The explicit `-config` path keeps the choice of config independent of the working directory.

<details>
<summary><strong>Codex</strong> &nbsp; · &nbsp; <code>config.toml</code></summary>

```toml
[mcp_servers.ssh-mcp]
command = 'C:\Tools\sshmcp\sshmcp.exe'
args = ['-config', 'C:\Users\you\.sshmcp\config.yaml']
```

[Codex MCP configuration](https://developers.openai.com/codex/mcp/)

</details>

<details>
<summary><strong>OpenCode</strong> &nbsp; · &nbsp; <code>opencode.json</code></summary>

```json
{
  "mcp": {
    "servers": {
      "ssh-mcp": {
        "type": "local",
        "command": ["/usr/local/bin/sshmcp", "-config", "/home/you/.sshmcp/config.yaml"]
      }
    }
  }
}
```

[OpenCode local server configuration](https://opencode.ai/docs/mcp-servers/)

</details>

<details>
<summary><strong>Other JSON clients</strong> &nbsp; · &nbsp; <code>mcpServers</code></summary>

```json
{
  "mcpServers": {
    "ssh-mcp": {
      "command": "C:\\Tools\\sshmcp\\sshmcp.exe",
      "args": ["-config", "C:\\Users\\you\\.sshmcp\\config.yaml"]
    }
  }
}
```

</details>

### 4. Check the connection

> Run `uname -s` on `lab` as the current user. Return the output and exit code. Do not change anything.

After restarting the client, look for 14 tools. The agent can call `ssh_exec` directly with the arguments below. On a Linux target, expect `Linux` and exit code `0`.

```json
{"connection_id":"lab","command":"uname -s"}
```

## Tool guide

Pick a task below. A saved `connection_id` reopens SSH on demand. Interactive terminals use a `terminal_id` local to the process that opened them.

| Task | Tools |
| --- | --- |
| Find a host or review history | `connection_list` · `connection_open` · `connection_close` · `connection_history` |
| Run commands and follow jobs | `ssh_exec` · `task_manage` |
| Read, preview and edit text | `remote_read` · `remote_edit` |
| Transfer and sync files | `sftp_transfer` · `sftp_manage` |
| Use a shell, TUI or serial port | `terminal_open` · `terminal_interact` · `terminal_view` · `terminal_close` |

<details>
<summary><strong>Profiles, history and jump hosts</strong></summary>

- Call `connection_list` with `compact: true` and `include_shared: true` to see which IDs are in use. `active` refers to this process. `active_on_machine` includes other processes using the same local database. The list omits saved hostnames, usernames, key paths and credentials.
- `connection_open` with `{"transport":"ssh","connection_id":"lab"}` probes the environment. Set `probe: false` to skip the shell probe or `refresh: true` to update it. Hosts without SFTP can still run commands. A first direct SSH registration needs a unique ID, description, host, username and authentication. It persists only after success.
- `ssh.jump_hosts` maps a saved target ID to one saved hop. Pass `forward_port` to `connection_open` to map a remote loopback service to a temporary local port on `127.0.0.1`. Closing the connection releases local sessions and forwards but preserves the profile.
- Filter history by `instance_id`, page with `before_id` or omit output with `summary: true`. For sensitive foreground commands or terminal turns, set `sensitive: true` to skip history. Commands and output can still appear in the client. Optional retention limits apply per connection on write.
- A timeout, an unknown outcome or a `history_warning` may follow successful execution. Check remote state before repeating any command.

</details>

<details>
<summary><strong>Editing a file without losing another change</strong></summary>

Call `remote_read` with `connection_id` and `path`. You can request one-based `start_line` and `end_line` or use a literal `contains` filter. Check `partial_line` for long lines. The returned `revision` covers the whole file.

For the opening example, replace `sha256:…` with that revision and send this preview to `remote_edit`.

```json
{
  "connection_id": "lab",
  "path": "/opt/app/config.ini",
  "expected_revision": "sha256:…",
  "edits": [{"old_text": "timeout=30", "new_text": "timeout=45"}],
  "dry_run": true
}
```

To apply an approved change, remove `dry_run` and keep the **original read revision**. The preview's revision describes the proposed file. On conflict, read again and review the new diff. Each edit must match exactly once unless you specify `count`.

Use `backup: true` when applying, or `restore_from` with the current revision to restore a backup. To create a file, use `expected_revision: "missing"` with `content`. Text editing supports up to 8 MiB of UTF-8 or BOM-marked UTF-16, including UTF-8 with BOM.

</details>

<details>
<summary><strong>Commands, explicit sudo and background jobs</strong></summary>

For an authorized administrator check, pass plain command text to `ssh_exec`. Elevation applies to the whole command, including the working directory change. Split mixed-privilege steps.

```json
{"connection_id":"lab","command":"id -u","sudo":true}
```

- Common handwritten sudo invocations return `USE_SUDO_FLAG` before execution. A missing SFTP subsystem alone is no reason to elevate.
- `non_interactive` tries noninteractive sudo. For `managed`, set `ssh.sudo_password_env.lab` to the **name** of a local environment variable on an already trusted profile. Supply it to the server outside chat. The command receives EOF on stdin. Never enter a password in command text or a terminal prompt.
- The target must allow the shell invocation through its sudo policy. On `SUDO_UNAVAILABLE`, stop and check locally. An elevated program can still exit with an error. Managed elevation applies only to single-host foreground commands.
- Use `output` to select `head`, `tail` or `both`. To run the same unprivileged foreground command in parallel, replace `connection_id` with up to eight distinct `connection_ids`. Results follow input order.

For a non-sensitive, non-interactive job in a trusted project, use `ssh_exec` with `background: true`.

```json
{"connection_id":"lab","command":"make test","working_dir":"/opt/app","background":true}
```

Save the returned `task_id`. On the same account, `task_manage` supports `list`, `status`, `read`, `wait`, `cancel` and `forget`. Continue reading from `next_offset` in bytes. Partial UTF-8 may come back as Base64. A wait timeout only ends the wait.

The host needs a writable `$HOME`, a POSIX shell and utilities including `setsid`, `nohup`, `mkfifo`, `head`, `tail` and `base64`. The first 16 MiB of combined output remain under `$HOME/.sshmcp-v2-jobs` until you forget the finished job. Reboots and session cleanup can stop jobs. Detached descendants may survive cancellation.

</details>

<details>
<summary><strong>Windows paths, SFTP and incremental sync</strong></summary>

- Use native paths for local files and keys. Use `/` for POSIX `path`, `remote_path` and `working_dir`, even from Windows. Avoid `..` in transfer and delete paths. The server rejects ambiguous remote path fields. Raw shell commands and terminal input pass through unchanged.
- `sftp_transfer` supports upload and download. Optional `expected_revision` protects a single upload. `sftp_manage` offers `list`, `stat`, `mkdir`, `rename` and `delete`. Page through listings with `offset` and `limit`. Rename requires an unused destination.
- To sync a directory from local to remote, use `operation: "sync"` with `dry_run: true`. Supply `exclude` globs as needed. The server compares SHA-256 hashes, reading via SFTP if remote hashing is unavailable. Review the plan and submit its `plan_revision`. Updates require `overwrite: true`. Pruning extra regular files also requires `delete_extra: true` and a complete reviewed plan of up to 100 changes. Directories are never pruned.
- Transfer commits are per file. Explicit unconditional overwrites use the last successful replacement. Newly created files default to private permissions. Ordinary permission bits are preserved where supported, ownership and ACLs can change. Earlier files remain after an interrupted directory transfer.
- No-replace uploads need `hardlink@openssh.com`, replacements need `posix-rename@openssh.com`. Missing extensions fail the operation. Local first-time configuration and no-replace publication require hard-link support. Recursive transfers reject symlinks. Check for active transfers before cleaning up abandoned `.sshmcp-*.tmp` files.

</details>

<details>
<summary><strong>Shells, full-screen programs and serial consoles</strong></summary>

Open a shell with `terminal_open`, exchange input and output with `terminal_interact`, then call `terminal_close`. Use `profile: "tui"` and `terminal_view` for full-screen SSH programs. The default wait mode is `quiet`. Use `until` for a known literal prompt. On `limit_reached`, continue from `next_offset`.

Discover local serial ports with `connection_list`. Pass one to `connection_open`, then use its returned ID with `terminal_open`.

```json
{"transport":"serial","device":"/dev/ttyUSB0","baud_rate":115200,"data_bits":8,"parity":"none","stop_bits":"1"}
```

The account running SSH MCP needs access to the device. On Linux this may require the `dialout` group. Closing the serial terminal releases the port.

</details>

## Local state and trust

**Treat access to a profile as access to that account.** Keep `~/.sshmcp/state.db` on a protected local disk, away from sync folders, shared drives and Git. It can contain authentication data and execution history. Keep its lock files in place. Set distinct absolute `state.database_path` values to isolate projects.

At startup, the server imports missing profiles from YAML. A conflicting target or credential for an existing ID stops startup. Cooperating local processes coordinate writes through the same database. Other machines and direct shell writes can still race.

SSH MCP handles host verification internally. IDEs sharing the same local state database reuse first-use bindings. The server never edits your OpenSSH files. An explicit SHA-256 pin under `ssh.pins` for `host:port` takes priority. Otherwise SSH MCP checks `ssh.known_hosts`, `SSHMCP_KNOWN_HOSTS` or `~/.ssh/known_hosts`. Strict mode ignores learned keys.

If a server offers multiple keys, SSH MCP can negotiate another trusted algorithm before authentication. A genuine mismatch blocks the request. After a legitimate rebuild, independently verify the replacement and configure the trusted public key or pin locally. Clients receive a short status with no fingerprint or local recovery instructions. A foreground timeout includes connection setup. [Security policy](SECURITY.md)

## Build and test

Use Go 1.25 or newer. On Windows, use `sshmcp.exe` as the output name.

```bash
git clone https://github.com/Cigarliu/ssh-mcp-server.git
cd ssh-mcp-server
go build -o sshmcp ./cmd/server
go test ./...
go vet ./...
```

Run `go test -race ./...` on a supported host. SSH and serial integration tests require explicit opt-in. [Reproduce the tests](QA.md) · [GitHub Actions](https://github.com/Cigarliu/ssh-mcp-server/actions/workflows/go.yml) · [MIT license](LICENSE)
