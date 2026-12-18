# SSH MCP Server 2.0 RC1

[English](README.md) | **简体中文**

面向 AI 客户端的 stdio MCP Server，用于安全地执行 SSH 命令、传输文件、操作交互式终端和串口控制台。连接档案与执行历史可由同一台机器上的多个 MCP 实例共享；模型后续只按稳定的连接 ID 操作，不会再次取得已保存的目标地址、用户名或认证信息。

## 主要能力

- SSH 命令执行、SFTP 上传下载和目录管理。
- SSH Shell/TUI 与串口终端，支持受控读写、输出偏移和明确完成状态。
- 基于 SQLite 的连接档案与命令历史，跨 MCP 实例和重启保留。
- 固定、面向模型的 14 个日常工具。
- 严格 stdio 协议边界：MCP 数据只写入 stdout，日志只写入 stderr。

## 2.0 使用指南

下载对应系统与架构的单个可执行文件。2.0 候选版覆盖 Windows、Linux、macOS 的 AMD64 与 ARM64，远端示例适用于 POSIX Shell。初次升级请关闭旧版进程，备份状态库和配置，再让每个 IDE 使用相同的新程序和本地状态库。

**主机身份验证**。默认读取本机 `~/.ssh/known_hosts`。可通过本地配置 `ssh.known_hosts` 或环境变量 `SSHMCP_KNOWN_HOSTS` 指定其他文件。也可在 `ssh.pins` 配置按 `主机名:端口` 匹配的可信 SHA-256 指纹。指纹设置优先。首次使用和指纹变化都要从独立渠道核对主机身份。工具参数无法关闭验证。

### 权限与凭据

普通命令直接使用已保存的 ID，按需重连。只有用户授权提权时才在 `ssh_exec` 中指定 `sudo: true`。

```json
{"connection_id":"lab","command":"id -u","sudo":true}
```

- `command` 填业务命令，无须前缀。常见手写 `sudo` 会返回 `USE_SUDO_FLAG`，本次未执行。提权覆盖整条命令和工作目录切换，请拆开普通与管理员操作。
- `managed` 表示服务从本地取得了提权凭据。`non_interactive` 表示只尝试免交互授权。两者均不预先保证目标的 sudo 策略允许执行。服务使用 `sudo -- /bin/sh -c` 的方式执行授权命令，严格限定可执行程序的策略可能拒绝。请保留原有最小权限策略。
- 在已配置的可信连接上，将 `ssh.sudo_password_env.lab` 设为存放测试机 sudo 密码的环境变量名，由 IDE 进程在本地提供。不要把密码值放在 YAML、命令、对话或终端里。示例中的环境变量名可以自定义。映射须绑定已有连接，避免首次注册时向新主机传送凭据。
- `SUDO_UNAVAILABLE` 表示未确认管理员命令启动，停止并在本地检查凭据及策略。命令已启动后返回非零退出码时，按业务失败处理。`timeout`、`unknown` 和历史写入警告都不能作为重放依据。
- 原始交互终端不做密码注入。手写命令检测只用于减少误用，无法隔离任意 Shell 输入。后台、批量及 SFTP 操作均不提供托管提权。

### 按任务选择工具

| 工具 | 参数与行为 |
| --- | --- |
| `connection_open` | 首次登记或显式探测。`probe: false` 跳过 Shell 环境探测，`refresh: true` 刷新缓存。返回系统、架构、Shell、工作目录和工具可用性。未提供 SFTP 的设备仍可使用 SSH |
| `connection_list` | `compact: true` 合并同名记录。`include_shared: true` 返回共享同一状态库的实例是否持有连接。`active` 仅指本进程 |
| `connection_close` | 释放本进程连接、终端和转发。保留连接档案与后台任务 |
| `connection_history` | `summary` 省略输出，`instance_id` 筛选来源，`before_id` 接续较早记录。`sensitive: true` 可让单次命令或交互跳过保存。保留条数、天数与字节数按连接配置，默认禁用清理 |
| `ssh_exec` | `output` 可选 `head`、`tail`、`both`，超长输出分流保留首尾。`connection_ids` 可替代单个 ID 明确指定最多八台主机，按输入顺序分开报告结果 |
| `task_manage` | 管理 `ssh_exec(background=true)` 创建的任务，支持 `list/status/read/wait/cancel/forget`。按任务 ID 和字节偏移获取结果 |
| `remote_read` | 用 `path`、`start_line`、`end_line` 和 `contains` 读取或检索。行号从 1 开始。返回整份文件的 `revision`。单行超长时检查 `partial_line` |
| `remote_edit` | `expected_revision` 必填。每项 `old_text` 默认恰好匹配一次。多项按顺序校验，全部成功后替换。`dry_run` 预览，`backup` 备份，`restore_from` 配合当前版本恢复。新建用 `expected_revision: "missing"` 与 `content` |
| `sftp_transfer` | 上传、下载、增量同步。单文件上传可带 `expected_revision`。默认禁止覆盖 |
| `sftp_manage` | `list/stat/mkdir/rename/delete`。分页用 `offset` 和 `limit`，递归列表返回相对路径。重命名使用 `destination` |
| `terminal_open`、`terminal_interact`、`terminal_view`、`terminal_close` | 交互式 SSH、TUI 和本机串口。终端 ID 仅在本进程有效。全屏视图仅用于 TUI |

### 多个 IDE 同时编辑

先读取文件，再把返回的实际版本填入修改请求。预览时仅返回变更范围的简短对比，`revision` 是拟写入内容的版本。正式提交仍须使用读取时的版本。

```json
{"connection_id":"lab","path":"/opt/app/config.ini","expected_revision":"sha256:…","edits":[{"old_text":"timeout=30","new_text":"timeout=45"}],"backup":true}
```

支持 8 MiB 以内的 UTF-8、带 BOM 的 UTF-8 和带 BOM 的 UTF-16，保留原编码与常用换行风格。收到 `VERSION_CONFLICT` 后重新读取并核对其他修改，禁止只更新版本号再次覆盖。共享同一本地状态库的协作实例会在提交阶段互斥，并重新核对内容。其他机器、直接执行的 Shell 命令及外部编辑器仍可与这一步竞争。无版本条件的显式覆盖采用最后一次成功提交的结果。

### 后台任务、同步和弱网

- 后台任务使用目标账户的 `$HOME/.sshmcp-v2-jobs`，要求可写的 HOME、POSIX Shell、`setsid`、`nohup`、`mkfifo`、`head`、`tail`、`base64` 等工具。无需常驻服务。仅用于非敏感、无交互任务。远端按任务保留前 16 MiB 合并输出，更多内容丢弃。请用 `forget` 清理已结束的记录。
- 其他 IDE 可在同一远程账户下查询。`read` 与 `wait` 使用 `next_offset` 续读。跨多字节字符的片段可能返回 Base64。`wait` 超时不等于命令失败。取消是尽力终止进程组，已独立脱离的后代可能存活。设备重启、清理登录会话的策略和远端掉电都可能终止任务。
- `operation: "sync"` 从本地目录单向同步到远端。用 `exclude` 指定 glob。优先通过远端 `sha256sum` 比较，缺少工具则通过 SFTP 读取校验。先用 `dry_run: true`，检查后携带 `plan_revision` 提交。更新文件需 `overwrite: true`。清理额外普通文件还须同时启用 `delete_extra` 并提供完整预览的版本。超过 100 项时请缩小清理范围。不自动删除目录。
- `ssh.jump_hosts` 将目标 ID 映射到另一条已保存连接，只允许单跳。`connection_open.forward_port` 将远端回环端口映射到本机 `127.0.0.1` 的临时端口。仅用于授权开发服务。SSH 断开后需重建转发。

## 安装

**候选版可使用 PR 的构建产物或从源码构建。** 下载与你的平台匹配的归档，解压后将 `sshmcp`（Windows 为 `sshmcp.exe`）放在稳定目录。配置示例和使用说明见仓库。

从源码构建需要 Go `1.25.0` 或更高版本：

```bash
git clone https://github.com/Cigarliu/ssh-mcp-server.git
cd ssh-mcp-server
git switch feat/ssh-mcp-v2
go build -o sshmcp ./cmd/server
```

首次启动时，如果未提供配置文件，服务会自动生成默认配置：

- Windows：`%USERPROFILE%\.sshmcp\config.yaml`
- macOS/Linux：`~/.sshmcp/config.yaml`

也可以使用 `-config <path>` 指定配置位置。

## MCP 客户端配置

将程序作为 stdio MCP Server 注册。以 Windows 为例：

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

在 macOS 或 Linux 上，将 `command` 和 `-config` 参数替换为对应的绝对路径。不要让服务在启动时请求 sudo 密码；这会占用 stdin 并破坏 MCP 握手。

## 连接与历史

首次直连 SSH 时，模型应根据用途创建一个简短、稳定、可读的 `connection_id`，同时提供用户可识别的 `description`：

```json
{
  "transport": "ssh",
  "connection_id": "prod-web-hk",
  "description": "香港生产 Web 服务，用于部署与日志排查",
  "host": "203.0.113.10",
  "username": "deploy",
  "private_key": "~/.ssh/id_ed25519"
}
```

成功连接后，后续会话和其他 MCP 实例只需：

```json
{ "transport": "ssh", "connection_id": "prod-web-hk" }
```

`connection_list` 仅返回连接 ID、描述、活动状态和本机串口；不会返回地址、用户名、密码或私钥路径。`connection_history` 可查询持久化的 `ssh_exec` 与 `terminal_interact` 记录。

已保存的连接可以直接执行普通命令。

```text
ssh_exec(connection_id, command)
```

交互式 Shell、REPL 或 TUI 使用：

```text
connection_open -> terminal_open -> terminal_interact -> terminal_close -> connection_close
```

`terminal_interact` 默认使用 `wait: "quiet"`。仅在已知完整提示符或分隔符时使用 `wait: "until"`；`until` 是字面量，不是正则表达式。返回 `limit_reached` 时使用 `next_offset` 继续读取。

原有 11 个工具名保留，新增 `remote_read`、`remote_edit` 和 `task_manage`。

## 配置与安全

最小配置：

```yaml
logging:
  level: info
  format: console
  output: stderr
```

默认状态数据库位于 `~/.sshmcp/state.db`；可通过以下配置覆盖：

```yaml
state:
  database_path: "/absolute/path/to/sshmcp-state.db"
```

SQLite 使用 WAL 和写入等待机制，允许同一台机器上的多个 MCP 实例共享状态。数据库包含连接参数和执行历史，必须存放在受保护的本地目录；不要将其放入 OneDrive、Dropbox、网络共享或版本控制。每次启动时，服务只导入数据库中缺少的 `hosts` 项。同一 ID 的目标或认证信息不一致时会停止启动并提示冲突。需要相互隔离的项目请使用不同的 ID 或独立的数据库绝对路径。升级前先关闭旧进程。运行中请保留数据库旁的锁文件。

### 多个 IDE 共用与文件传输

- 本地文件和密钥使用本机路径。即使 IDE 运行在 Windows，`remote_path` 和 POSIX `working_dir` 也使用 `/`。传输和删除时请使用不含 `..` 的路径。服务会拒绝含反斜杠或 Windows 盘符的远程路径。请核实建议路径后再重试。Shell 命令和终端原始输入保持原样。
- 多个实例同时首次注册同一 ID 时，只有一个成功，其余收到冲突或占用提示。活动会话归各自进程所有。历史可通过 `instance_id` 区分来源。出现 `history_warning` 时，操作可能已经执行，切勿为了补历史而重复执行。
- 传输按文件提交。新文件默认使用私有权限。替换时会尽量保留原文件的普通权限位，所有者与 ACL 可能变化。多个显式覆盖以最后一次成功替换为准。目录传输中途失败时，之前已完成的文件会保留。
- 禁止覆盖的上传需要服务端支持 `hardlink@openssh.com`，允许覆盖的上传需要 `posix-rename@openssh.com`。缺少对应扩展时会报错。首次创建配置和禁止覆盖的本地写入需要文件系统支持硬链接。递归传输遇到符号链接条目会停止。强制结束进程可能留下 `.sshmcp-*.tmp`，清理前请确认没有正在进行的传输。

详见 [QA 验证记录和复测方法](QA.md)。

完整字段见 [config.example.yaml](config.example.yaml)。安全问题和凭据处理规则见 [SECURITY.md](SECURITY.md)。

## 串口

先调用 `connection_list` 获取本机可见串口，再通过 `connection_open` 建立连接：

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

在 Linux 上，运行服务的账户必须具有设备访问权限，通常需要加入 `dialout` 组后重新登录。

## 开发与维护

```bash
go test ./...
go vet ./...
go test -race ./...
```

本地 SSH 与串口集成测试均为显式 opt-in，不会在默认测试中访问设备或读取真实凭据。

维护者推送版本 tag 后，GitHub Actions 会构建 Linux（amd64、arm64）、macOS（amd64、arm64）和 Windows（amd64、arm64）归档，并创建对应 Release：

```bash
git tag -a vX.Y.Z -m "Release vX.Y.Z"
git push origin vX.Y.Z
```

发布构建会将 tag 注入 MCP 的服务版本。GitHub Release 页面是各版本的变更说明与下载入口。

## License

See [LICENSE](LICENSE).
