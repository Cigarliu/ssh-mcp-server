# Security Policy

## Reporting a Vulnerability

Do not report vulnerabilities, credentials, host names, or connection logs in public issues. Use GitHub's private vulnerability reporting for this repository. If that channel is unavailable, contact the repository owner through a private GitHub channel.

Include the affected version, reproduction steps, expected impact, and any mitigations you have already applied. Do not include working credentials unless explicitly requested through a secure channel.

## Operational Guidance

- Treat `~/.sshmcp/state.db` as sensitive: it contains registered connection parameters and execution history.
- Keep the state database on a protected local disk. Do not sync it to shared folders, cloud drives, or source control.
- Use SSH keys or short-lived credentials where possible. Never commit passwords, private keys, `.env` files, local configuration, or database files.
- Credentials exposed in repository history before August 20, 2026 must be rotated and considered compromised.

## 2.0 trust boundaries

- RC2 defaults to `host_key_policy: accept-new` under `ssh`, including upgrades with no policy in the configuration. The first connection to an unknown endpoint trusts the network. An impostor could capture password credentials or receive a command. Use `strict` and independently provisioned public keys or pins for sensitive hosts. Set this locally before the first connection. MCP tools cannot change this policy.
- The server stores a first-use binding by host and port in the protected state database before user authentication. Concurrent processes cannot replace it. Keep this database when upgrading. A fresh database cannot know previous first-use bindings. A trusted pin or matching OpenSSH record takes precedence over learned trust. An explicit missing or unreadable trust file without a pin blocks login. A mismatch never triggers automatic key replacement.
- After legitimate key rotation, verify identity through a separate trusted channel. Provision the verified key or pin locally and reopen the session. Never let an agent resolve the conflict by changing trust files. SSH MCP sends no host key diagnostics to the model. Other local tools available to a client may have independent filesystem access.
- Treat access to a profile as access to its SSH account. Use least-privilege accounts. Manual sudo detection is an ergonomic guardrail. Raw shells still execute user-provided commands.
- A configured sudo environment variable enables elevation for that trusted profile. Keep the value out of commands, tool arguments and chat. The server uses a separate stdin stream and disconnects the command's stdin. Never weaken sudoers to satisfy a tool.
- Connection passwords and saved history can contain sensitive data. Prefer private keys, restrict state directory access, and disable history when appropriate. Heuristic filtering cannot recognize every secret. Detached jobs retain scripts temporarily and merged output on the remote host. Use only non-sensitive commands and forget completed jobs.
- The optional live-agent regression transmits only synthetic test prompts, tool definitions and scoped fixture responses. Run it on an isolated test account with a separate API key supplied through stdin.
