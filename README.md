# SSH MCP Server 2.0 RC1

**English** | [简体中文](README.zh-CN.md)

A stdio MCP server for AI clients that need SSH command execution, file transfer, interactive terminals, and serial consoles. Connection profiles and execution history are shared by MCP instances on the same machine. After a profile is registered, models operate through a stable connection ID instead of receiving saved targets, usernames, or authentication details again.

## Highlights

- SSH command execution, SFTP transfer, and directory management.
- SSH shell/TUI and serial terminals with controlled read/write turns, stream offsets, and explicit completion states.
- SQLite-backed connection profiles and execution history that survive restarts and are shared across local MCP instances.
- A fixed, model-oriented surface of fourteen everyday tools.
- Strict stdio boundaries: MCP data uses stdout only; logs use stderr only.

## 2.0 migration and tool guide

The candidate builds as one standalone executable for Linux, Windows and macOS on amd64 and arm64. Remote command examples assume a POSIX shell. Stop old instances and back up the local database before switching every IDE to the new binary.

**Host verification is mandatory.** Provision trusted entries in `~/.ssh/known_hosts`, set `ssh.known_hosts` or `SSHMCP_KNOWN_HOSTS`, or configure a verified fingerprint in `ssh.pins` under the exact `host:port` key. A configured pin takes precedence. Verify new or changed keys independently. Tools cannot disable verification.

**Elevation is explicit.** For an authorized administrator check, call `ssh_exec` with `{"connection_id":"lab","command":"id -u","sudo":true}`. Omit any literal sudo prefix. The flag covers the entire command, including a working directory change. Split mixed-privilege operations. Common manual invocations return `USE_SUDO_FLAG` before dispatch.

- Set `ssh.sudo_password_env.lab` to the **name** of a locally provided environment variable for a pre-provisioned, trusted profile. Never paste a password into the chat, command, or terminal. No managed injection occurs in raw terminals, file operations, background or batch calls.
- `managed` uses stdin with a fresh challenge. The payload receives EOF. `non_interactive` only tries noninteractive sudo. Policy must permit the requested shell invocation. Keep least-privilege policies in place. Stop on `SUDO_UNAVAILABLE`. A nonzero command exit after successful elevation is a command failure. Never replay uncertain execution or a missing history entry.
- For ordinary work, use a saved ID directly. SSH tools reconnect on demand. `connection_open` probes POSIX environment and SFTP capabilities. Set `probe=false` to skip the shell probe or `refresh=true` to refresh. Shell-only hosts are supported. `connection_list(compact=true, include_shared=true)` distinguishes local activity from shared machine activity.
- `connection_history` accepts `summary`, `instance_id` and `before_id`. Set `sensitive=true` for a private command or terminal interaction. Optional history limits apply per connection on write. `ssh_exec` supports head/tail/both output selection or up to eight explicit `connection_ids` for a foreground batch.
- `remote_read` accepts `path`, one-based `start_line` and `end_line`, and a literal `contains` filter. Use the full document revision for `remote_edit.expected_revision`. Sequential `edits` have `old_text`, `new_text` and an expected `count` (default one). Use `dry_run` for a bounded preview. Set `backup` or restore with `restore_from` and the current revision. New files require `"missing"` and `content`. The text limit is 8 MiB. UTF-8, UTF-8 BOM and UTF-16 BOM are supported.
- On `VERSION_CONFLICT` re-read and merge before resubmitting. Publication locks coordinate processes sharing a local database. External writers, other machines, and arbitrary shell input can still race. Single-file uploads optionally accept an expected revision.
- `sftp_transfer(operation="sync")` compares a local directory with the remote using SHA-256. Remote checksums avoid unnecessary downloads when available. Supply exclusion globs, inspect `dry_run` and submit the returned `plan_revision`. Updates require `overwrite`. Removing extra regular files requires `delete_extra` and a complete reviewed plan (at most 100 changes). Directories are never pruned. `sftp_manage` adds stat, rename to an unused destination and list offsets.
- `ssh_exec(background=true)` runs a non-sensitive detached job. `task_manage` supports list, status, read, wait, cancel and forget. Resume with a task ID and byte offset after a reconnect. Partial UTF-8 chunks may be Base64. The remote account needs writable `$HOME/.sshmcp-v2-jobs`, POSIX shell utilities, setsid, nohup, mkfifo, head, tail and base64. Only the first 16 MiB of merged output are retained. Forget completed jobs to clear logs. Cancel targets the child group. Logout policy, reboot or power loss can terminate the job. Detached descendants may survive cancellation.
- `ssh.jump_hosts` maps saved targets to one saved hop. `connection_open.forward_port` forwards a remote loopback port to an ephemeral local loopback port until the SSH connection closes.

## Install

**For this candidate, use the PR artifact or build from source.** Download the archive for your platform, extract it, and place `sshmcp` (`sshmcp.exe` on Windows) in a stable directory. Configuration examples and documentation are in this repository.

Building from source requires Go `1.25.0` or newer:

```bash
git clone https://github.com/Cigarliu/ssh-mcp-server.git
cd ssh-mcp-server
git switch feat/ssh-mcp-v2
go build -o sshmcp ./cmd/server
```

On first start, the server writes a default configuration when none exists:

- Windows: `%USERPROFILE%\.sshmcp\config.yaml`
- macOS/Linux: `~/.sshmcp/config.yaml`

Pass `-config <path>` to use a different file.

## MCP Client Configuration

Register the binary as a stdio MCP server. For example, on Windows:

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

On macOS or Linux, use the corresponding absolute paths. Do not make a stdio MCP server request a sudo password at startup: it consumes stdin and breaks the MCP handshake.

## Connections and History

For a first direct SSH connection, the model should create a short, stable, readable `connection_id` and a user-facing `description`:

```json
{
  "transport": "ssh",
  "connection_id": "prod-web-hk",
  "description": "Hong Kong production web server for deployments and log triage",
  "host": "203.0.113.10",
  "username": "deploy",
  "private_key": "~/.ssh/id_ed25519"
}
```

After a successful connection, later conversations and MCP instances need only:

```json
{ "transport": "ssh", "connection_id": "prod-web-hk" }
```

`connection_list` returns only IDs, descriptions, active state, and locally visible serial ports. It never returns saved addresses, usernames, passwords, or private-key paths. `connection_history` reads durable `ssh_exec` and `terminal_interact` records.

For a saved ID, a single call is enough.

```text
ssh_exec(connection_id, command)
```

For interactive shells, REPLs, and TUIs:

```text
connection_open -> terminal_open -> terminal_interact -> terminal_close -> connection_close
```

`terminal_interact` defaults to `wait: "quiet"`. Use `wait: "until"` only for a known complete prompt or delimiter; `until` is a literal, not a regular expression. When the result is `limit_reached`, continue with `next_offset`.

## Tool Surface

The fourteen tools include the original eleven plus `remote_read`, `remote_edit` and `task_manage`. Use `connection_id` for SSH and `terminal_id` for a local interactive handle.

## Configuration and Security

Minimal configuration:

```yaml
logging:
  level: info
  format: console
  output: stderr
```

The default state database is `~/.sshmcp/state.db`. Override it when needed:

```yaml
state:
  database_path: "/absolute/path/to/sshmcp-state.db"
```

SQLite uses WAL and a write wait so several MCP instances on the same machine can share state. The database contains connection parameters and execution history. Keep it in a protected local directory; never place it in OneDrive, Dropbox, a network share, or source control. On startup, missing `hosts` entries are imported from YAML. If a saved ID points to another target or uses different credentials, startup stops with a conflict. Use distinct IDs or separate absolute database paths for isolated projects. Shut down old instances before upgrading. Keep the database and companion lock files together.

### Concurrent clients and file transfers

- Use native paths for `local_path` and local keys. Use forward slashes for `remote_path` and POSIX `working_dir`, even from Windows. Avoid `..` in transfer and delete paths. Ambiguous Windows paths are rejected. Review corrections before retrying. Raw shell commands and interactive input retain their original semantics.
- Overlapping first registrations of one ID produce one owner and an explicit conflict. Live sessions remain process-local. History includes an `instance_id`. A `history_warning` means the operation may already have run. Do not replay it just to recover history.
- Transfers publish each completed file separately. New files default to private permissions. Replacement preserves ordinary destination permission bits where supported, but may change ownership or ACLs. Concurrent explicit overwrites use the last successful replacement. A failed directory transfer can leave previously completed files.
- No-replace uploads require `hardlink@openssh.com`, overwrite uploads require `posix-rename@openssh.com`. A missing extension fails the operation. First-time config creation and local no-replace publication need hard-link support. Recursive transfers reject symlink entries. A killed process may leave a hidden `.sshmcp-*.tmp` file. Check that no transfer is active before removing it.

See [QA.md](QA.md) for validation and reproduction steps.

See [config.example.yaml](config.example.yaml) for all fields. See [SECURITY.md](SECURITY.md) for security reporting and credential handling.

## Serial

Use `connection_list` to find locally visible serial ports, then open one with `connection_open`:

```json
{
  "transport": "serial",
  "device": "/dev/ttyUSB0",
  "baud_rate": 115200,
  "data_bits": 8,
  "parity": "none",
  "stop_bits": "1"
}
```

On Linux, the account running the server needs device access, commonly by joining the `dialout` group and signing in again.

## Development and Maintenance

```bash
go test ./...
go vet ./...
go test -race ./...
```

Local SSH and serial integration tests are explicitly opt-in. Default tests do not connect to devices or read real credentials.

When a maintainer pushes a version tag, GitHub Actions builds Linux (amd64, arm64), macOS (amd64, arm64), and Windows (amd64, arm64) archives and creates the matching GitHub Release:

```bash
git tag -a vX.Y.Z -m "Release vX.Y.Z"
git push origin vX.Y.Z
```

Release builds inject the tag into the MCP server version. The GitHub Release page is the download and release-notes entry point for each version.

## License

See [LICENSE](LICENSE).
