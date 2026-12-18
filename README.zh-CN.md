<p align="center">
  <img src="docs/ssh-mcp.svg" width="100%" alt="SSH MCP — 面向 AI 编程助手的远程终端、文件与串口工具">
</p>

<p align="center">
  <strong>用 SSH MCP 让 AI 编程助手操作远程主机和本机串口。</strong><br>
  单文件运行，多个 IDE 共用连接档案。重连后可继续查看远端任务。
</p>

<p align="center">
  <a href="https://github.com/Cigarliu/ssh-mcp-server/releases/tag/v2.0.0-rc.2"><strong>下载 2.0 RC2</strong></a> &nbsp; · &nbsp;
  <a href="#快速开始">接入</a> &nbsp; · &nbsp;
  <a href="#工具指南">工具</a> &nbsp; · &nbsp;
  <a href="README.md"><strong>English</strong></a>
</p>

## 两个 IDE 同时改一份配置

> 在 `lab` 上把 `/opt/app/config.ini` 的 `timeout` 从 30 改成 45。先给我看差异，等我确认再写入。

```diff
@@ line 2 @@
-timeout=30
+timeout=45
```

你在看预览时，另一个 IDE 改了端口。**用旧版本提交会收到 `VERSION_CONFLICT`**。Agent 可以重新读取文件，保留别人改过的端口，再让你确认超时时间的变更。

## 快速开始

### 1. 选择运行平台

按 **IDE 所在电脑**的系统和架构下载。把 `sshmcp` 或 `sshmcp.exe` 解压到固定目录，远端无需安装。

| 系统 | x64 · AMD64 | ARM64 |
| --- | --- | --- |
| **Windows** | [x64 · ZIP](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/sshmcp_2.0.0-rc.2_windows_amd64.zip) | [ARM64 · ZIP](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/sshmcp_2.0.0-rc.2_windows_arm64.zip) |
| **macOS** | [Intel · tar.gz](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/sshmcp_2.0.0-rc.2_darwin_amd64.tar.gz) | [Apple silicon · tar.gz](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/sshmcp_2.0.0-rc.2_darwin_arm64.tar.gz) |
| **Linux** | [x64 · tar.gz](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/sshmcp_2.0.0-rc.2_linux_amd64.tar.gz) | [ARM64 · tar.gz](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/sshmcp_2.0.0-rc.2_linux_arm64.tar.gz) |

[SHA256SUMS](https://github.com/Cigarliu/ssh-mcp-server/releases/download/v2.0.0-rc.2/SHA256SUMS) · [全部版本](https://github.com/Cigarliu/ssh-mcp-server/releases) · [1.0.6 版文档](https://github.com/Cigarliu/ssh-mcp-server/tree/v1.0.6)

**从 1.x 或 RC1 升级**时，先关闭各个 IDE 的旧进程，备份 `~/.sshmcp` 和自定义状态库，再统一切换程序。以下说明适用于 **2.0 RC2 预发布版**。

### 2. 在本机保存连接

**首次连接**时，RC2 默认启用 `accept-new`。首次遇到未知主机和端口时，SSHMCP 自动在本地状态库中记住密钥指纹。如果首次连接被冒充，可能记住错误的密钥。在不可信网络中，请预先在配置文件的 `ssh` 节点下设置 `host_key_policy: strict` 并配置独立核实过的主机公钥或固定指纹。

把下面的配置保存为 `~/.sshmcp/config.yaml`，Windows 对应 `%USERPROFILE%\.sshmcp\config.yaml`。替换主机名、用户名和私钥路径，建议使用权限受限的专用账户。

```yaml
hosts:
  lab:
    host: lab.example.org
    port: 22
    username: deploy
    private_key_path: ~/.ssh/id_ed25519
    description: Linux test host
```

`lab` 是 Agent 使用的连接名。私钥和密码留在本机。如果已有 `hosts` 配置，只需在其中添加 `lab`。[完整配置示例](config.example.yaml)

### 3. 接入 IDE

选一种 **stdio** 配置，把两个绝对路径改成实际位置，再合并到已有设置中。显式指定 `-config`，可以避免 IDE 从不同项目目录启动时读到其他配置。

<details>
<summary><strong>Codex</strong> &nbsp; · &nbsp; <code>config.toml</code></summary>

```toml
[mcp_servers.ssh-mcp]
command = 'C:\Tools\sshmcp\sshmcp.exe'
args = ['-config', 'C:\Users\you\.sshmcp\config.yaml']
```

[Codex 官方配置说明](https://developers.openai.com/codex/mcp/)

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

[OpenCode 本地服务配置说明](https://opencode.ai/docs/mcp-servers/)

</details>

<details>
<summary><strong>其他 JSON 客户端</strong> &nbsp; · &nbsp; <code>mcpServers</code></summary>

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

### 4. 试一次只读操作

> 用当前用户在 `lab` 上执行 `uname -s`，告诉我输出和退出码。不要修改任何文件。

重启客户端后应能看到 14 个工具。Agent 可以直接用下列参数调用 `ssh_exec`。如果目标是 Linux，预期输出为 `Linux`，退出码为 `0`。

```json
{"connection_id":"lab","command":"uname -s"}
```

## 工具指南

已保存的 `connection_id` 可以按需重连。交互终端使用 `terminal_id`，只在打开它的进程内有效。

| 任务 | 可用工具 |
| --- | --- |
| 查找主机、管理连接和历史 | `connection_list` · `connection_open` · `connection_close` · `connection_history` |
| 执行命令、跟踪后台任务 | `ssh_exec` · `task_manage` |
| 读取、预览和修改文本 | `remote_read` · `remote_edit` |
| 传输、同步和管理文件 | `sftp_transfer` · `sftp_manage` |
| 操作 Shell、TUI 和串口 | `terminal_open` · `terminal_interact` · `terminal_view` · `terminal_close` |

<details>
<summary><strong>连接档案、共享历史与跳板机</strong></summary>

- 调用 `connection_list` 时传入 `compact: true` 和 `include_shared: true`。其中 `active` 表示当前进程是否持有连接，`active_on_machine` 还包括共用本地状态库的其他进程。列表隐藏已保存的地址、用户名、私钥路径和凭据。
- 用 `{"transport":"ssh","connection_id":"lab"}` 调用 `connection_open` 探测环境。设置 `probe: false` 跳过 Shell 探测，`refresh: true` 刷新缓存。没有 SFTP 也能执行命令。首次直接登记主机时需提供唯一 ID、描述、地址、用户名与认证信息，连接成功后才保存。
- 用 `ssh.jump_hosts` 将目标 ID 映射到已保存的跳板机 ID，支持单跳。给 `connection_open` 传入 `forward_port`，可把远端回环服务映射到本机 `127.0.0.1` 的临时端口。关闭连接时释放本进程的终端和转发，保留连接档案。
- 历史记录可按 `instance_id` 筛选，按 `before_id` 翻页，使用 `summary: true` 省略输出。敏感的前台命令或终端交互可用 `sensitive: true` 跳过历史保存，客户端仍可看到输入与输出。历史保留策略按连接配置，在写入时执行。
- 收到 `timeout`、`unknown` 或 `history_warning` 时，命令可能已经执行。先检查远端状态再决定下一步。

</details>

<details>
<summary><strong>预览、提交与恢复文件</strong></summary>

用 `connection_id` 和 `path` 调用 `remote_read`。可以按从 1 开始的 `start_line`、`end_line` 读取，或用 `contains` 精确筛选含指定文本的行。超长行要检查 `partial_line`。返回的 `revision` 始终代表整个文件。

以上面的超时配置为例，把 `sha256:…` 换成读取时拿到的版本，再调用 `remote_edit` 预览。

```json
{
  "connection_id": "lab",
  "path": "/opt/app/config.ini",
  "expected_revision": "sha256:…",
  "edits": [{"old_text": "timeout=30", "new_text": "timeout=45"}],
  "dry_run": true
}
```

确认后去掉 `dry_run`，保留**读取时的原始版本**。预览返回的 `revision` 属于拟写入的内容。如果发生冲突，先重读并检查新的差异。多项修改按顺序校验，默认每项恰好匹配一次，可用 `count` 指定次数。

提交时用 `backup: true` 备份。恢复时提供 `restore_from` 和当前版本。新建文件使用 `expected_revision: "missing"` 和 `content`。支持 8 MiB 以内的 UTF-8、带 BOM 的 UTF-8 和带 BOM 的 UTF-16 文本。

</details>

<details>
<summary><strong>普通命令、sudo 提权与后台任务</strong></summary>

仅在获得授权后才给 `ssh_exec` 设置 `sudo: true`。提权范围包括工作目录切换和整条命令。普通操作和管理员操作请分开执行。

```json
{"connection_id":"lab","command":"id -u","sudo":true}
```

- 常见的手写 sudo 命令会在执行前收到 `USE_SUDO_FLAG`。远端缺少 SFTP 时，先尝试普通 SSH 读取。
- `non_interactive` 只尝试免交互提权。使用 `managed` 时，把已登记且可信的连接对应的 `ssh.sudo_password_env.lab` 设为本地**环境变量名**，由本机向服务进程提供变量值。业务命令的标准输入会收到 EOF。不要把密码写进对话、命令或终端。
- 目标机的 sudo 策略必须允许相应的 Shell 调用。收到 `SUDO_UNAVAILABLE` 时停止，在本机核查凭据和策略。成功提权后，业务命令仍可能执行失败。托管提权仅适用于单台主机的前台命令。
- 用 `output` 选择输出的 `head`、`tail` 或 `both`。批量执行普通前台命令时，把 `connection_id` 换成最多八个不同 ID 组成的 `connection_ids`，并行执行后按输入顺序返回。

在可信项目中运行无敏感信息、无需交互的长任务，可以这样调用 `ssh_exec`。

```json
{"connection_id":"lab","command":"make test","working_dir":"/opt/app","background":true}
```

保存返回的 `task_id`。使用同一远端账户时，可通过 `task_manage` 执行 `list`、`status`、`read`、`wait`、`cancel` 和 `forget`。按 `next_offset` 字节偏移续读。跨 UTF-8 字符边界的内容可能以 Base64 返回。等待超时后仍可继续查询。

远端需要可写的 `$HOME`、POSIX Shell 及 `setsid`、`nohup`、`mkfifo`、`head`、`tail`、`base64` 等工具。合并输出的前 16 MiB 保存在 `$HOME/.sshmcp-v2-jobs`，任务结束后用 `forget` 清理。设备重启或系统清理登录会话可能终止任务。取消操作可能无法终止已脱离进程组的子进程。

</details>

<details>
<summary><strong>Windows 路径、文件传输和增量同步</strong></summary>

- 本地文件和密钥按本机路径填写。即使 IDE 在 Windows 上，远端 POSIX 的 `path`、`remote_path` 和 `working_dir` 也统一用 `/`。传输和删除路径避免使用 `..`。服务会拒绝带反斜杠或盘符的远端路径字段。Shell 命令和终端输入按原文传递。
- 用 `sftp_transfer` 上传和下载。单文件上传可用 `expected_revision` 防止覆盖新版本。用 `sftp_manage` 执行 `list`、`stat`、`mkdir`、`rename` 和 `delete`。列表支持 `offset` 和 `limit` 分页。重命名时目标不能已存在。
- 从本地向远端同步目录时，先传 `operation: "sync"` 和 `dry_run: true`，按需加上 `exclude` 排除规则。服务优先通过远端 SHA-256 比较，缺少工具时通过 SFTP 读取校验。确认后携带 `plan_revision` 提交。更新已有文件需要 `overwrite: true`。清理额外普通文件还需要 `delete_extra: true` 和已审核的完整计划，最多 100 项变更。不会自动删除目录。
- 传输按文件提交。无版本条件的显式覆盖以最后一次成功替换为准。新文件默认使用私有权限。替换时尽量保留普通权限位，所有者和 ACL 可能变化。目录传输中断后，已完成的文件会保留。
- 禁止覆盖的上传需要 `hardlink@openssh.com`，允许覆盖的上传需要 `posix-rename@openssh.com`，缺少对应扩展时会报错。本地首次创建配置和禁止覆盖的写入需要硬链接支持。递归传输拒绝符号链接。清理残留的 `.sshmcp-*.tmp` 之前，请先确认没有正在进行的传输。

</details>

<details>
<summary><strong>交互式 Shell、全屏程序与串口</strong></summary>

用 `terminal_open` 打开终端，调用 `terminal_interact` 收发内容，结束后用 `terminal_close` 释放。SSH 全屏程序用 `profile: "tui"` 配合 `terminal_view`。默认以 `quiet` 模式等待输出。已知完整提示符时可用 `until` 匹配字面文本。收到 `limit_reached` 后从 `next_offset` 续读。

先用 `connection_list` 查看本机串口，再用下面的参数调用 `connection_open`，将返回的 ID 交给 `terminal_open`。

```json
{"transport":"serial","device":"/dev/ttyUSB0","baud_rate":115200,"data_bits":8,"parity":"none","stop_bits":"1"}
```

运行 SSH MCP 的账户需要设备访问权限。Linux 上可能需要加入 `dialout` 组。关闭串口终端会一并释放串口。

</details>

## 本地状态与安全

**能使用连接档案，就能以对应账户操作主机。** `~/.sshmcp/state.db` 可能包含认证信息和执行历史。请存放在受保护的本地磁盘，远离云同步目录、共享盘和 Git。保留数据库旁的锁文件。需要隔离不同项目时，分别设置独立的 `state.database_path` 绝对路径。

启动时仅导入 YAML 中尚未登记的档案。已有 ID 的目标或凭据发生冲突会中止启动。共用本地数据库的进程之间会协调写入，其他电脑和直接执行的 Shell 命令仍可能同时修改文件。

主机身份由 SSHMCP 内部校验。共用同一状态库的 IDE 自动复用首次信任记录，程序不会改写 OpenSSH 文件。优先使用 `ssh.pins` 中按 `主机名:端口` 配置的 SHA-256 指纹。未设置固定指纹时，依次选择 `ssh.known_hosts`、`SSHMCP_KNOWN_HOSTS` 或 `~/.ssh/known_hosts`。严格模式不采用自动记住的指纹。

如果主机提供多种密钥，SSHMCP 可在身份认证前自动协商另一种受信算法。真正的密钥冲突仍会阻止连接。设备重装后，请通过独立渠道确认新密钥，在本地配置可信公钥或固定指纹。Agent 只收到简短的状态，不会拿到指纹或本地修复步骤。前台命令的超时预算包含建连时间。[安全说明](SECURITY.md)

## 构建与测试

使用 Go 1.25 或更新版本。Windows 下请将输出文件名改为 `sshmcp.exe`。

```bash
git clone https://github.com/Cigarliu/ssh-mcp-server.git
cd ssh-mcp-server
go build -o sshmcp ./cmd/server
go test ./...
go vet ./...
```

支持竞态检测的平台可运行 `go test -race ./...`。SSH 和串口集成测试需显式启用。[复测步骤](QA.md) · [GitHub Actions](https://github.com/Cigarliu/ssh-mcp-server/actions/workflows/go.yml) · [MIT 许可证](LICENSE)
