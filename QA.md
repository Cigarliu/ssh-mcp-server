# 多实例与跨平台文件操作 QA

基线为 `1065da2`。本次验收范围包括多个 stdio 进程共用状态、远程路径、文件传输、会话和终端并发。每个测试只使用临时数据。持续集成结果以 PR 最新提交的 GitHub Actions 记录为准。

## 修复与回归

| 场景 | 修复前的证据或风险 | 验收结果 |
| --- | --- | --- |
| 目录递归 | 上传回调再次取写锁，6 秒超时栈停在 `RWMutex.Lock` | 上传再下载 1,000 个文件，逐文件比较内容，包含中文、空格和空目录 |
| Windows 到 POSIX | 非法反斜杠路径成功创建，远程父目录使用了本机分隔符 | 检查 SFTP 请求字节中的父目录和文件名，拒绝歧义参数，删除不自动改写 |
| 多个写入者 | 原版并发传输出现内容对应长度 131079、实际长度 131083 的文件 | 每组 12 个独立 SFTP 会话，分别测试上传和下载。禁覆盖仅一个成功，允许覆盖的最终文件完整 |
| Windows 重命名 | [初次 Windows CI](https://github.com/Cigarliu/ssh-mcp-server/actions/runs/50216821343) 中 12 个覆盖请求有 4 个收到拒绝访问 | 只在服务器明确报告普通失败且临时文件仍存在时重试重命名，最多重试 5 次。[复测](https://github.com/Cigarliu/ssh-mcp-server/actions/runs/50217235953) 通过，另重复 5 轮 |
| 多进程首次启动 | 先检查后直接写配置存在竞争，客户端正常断开偶发致命 EOF | 20 个实际 stdio 子进程共用空目录，逐一检查初始化响应和退出状态。连续 4 轮通过 |
| 共享 SQLite | 连接重建后可能丢失等待时间与外键设置 | 20 个状态写入进程，2,000 个不同档案、1 个争用 ID、100,000 条唯一历史。核对来源数、记录数与 `integrity_check=ok` |
| 升级和冲突 | 旧库缺少来源字段，同名 YAML 项可能静默选错目标 | 旧记录可读，重建连接后检查外键和 5 秒等待，目标不一致时整批回滚，错误不含测试密码 |
| 断写与历史失败 | 直接写最终路径，历史失败只有日志 | 两个本机 MCP 进程连接 OpenSSH。上传 96 MiB 文件过程中终止写入进程，原文件逐字节不变。触发器拒绝历史插入时仍返回命令结果和 `history_warning` |
| 终端 | 已收到 `ready> ` 却报告超时，超长数据块会少算流偏移 | 在同一次加锁中捕获快照和通知通道，终端测试重复 100 轮。8 个并行打开请求使用同一终端 ID |
| 重复运行 | SDK 关闭共享标准输入后，第二轮启动测试读到已关闭文件 | 测试使用独立传输和真实 MCP 客户端握手，标准输入输出由独立进程用例验证 |

本地使用 Linux amd64、Go 1.26.12 和 SQLite 3.53.1。带 SSH、交互式 Shell、TUI 和虚拟串口的完整竞态检测运行了 3 轮，每轮 140 个顶层测试均通过。无测试的 `internal/buildinfo` 不计入总数。终端使用回环 SSH 服务与 Linux 伪终端，命令及文件故障注入使用本机 OpenSSH。原生 Windows 测试使用 Windows 执行器及进程内 SFTP 服务，未使用实体 Windows 主机直连另一台 Linux 主机。未验证物理串口、网络共享盘、掉电恢复或所有厂商的 SFTP 扩展。

## 可重复检查

以下命令从仓库根目录执行。未配置测试设备时，可选的 SSH 和串口测试会跳过。CI 使用默认测试与独立压力测试，外部设备集成单独运行。

```bash
go mod verify
go mod tidy -diff
go vet ./...
go test -race -count=1 ./...
go test -race -count=100 ./pkg/terminal
SSHMCP_STRESS=1 go test -race -count=1 -timeout=6m -v \
  -run 'TestSimultaneousFirstStart|TestMultiProcessState|TestDirectoryRoundTrip' \
  ./cmd/server ./internal/state ./pkg/sshmcp
```

在 Windows PowerShell 中运行以下命令。

```powershell
go test -count=1 ./...
go test -count=5 -run 'TestConcurrentPublish|TestRemotePathsOnWire' ./pkg/sshmcp
```

### 本机 OpenSSH 故障注入

仅在隔离的 Linux 测试环境使用。要求 SSH 服务监听回环地址，测试账户与运行脚本的用户相同，支持公钥登录、Shell 和 OpenSSH SFTP 扩展，并能读写同一临时目录。使用临时密钥。脚本只终止它创建的子进程，创建的触发器仅存在于临时数据库。

```bash
go build -race -o ./bin/sshmcp ./cmd/server
export SSHMCP_LOCAL_SSH_HOST=127.0.0.1
export SSHMCP_LOCAL_SSH_PORT=2222
export SSHMCP_LOCAL_SSH_USER="$(id -un)"
export SSHMCP_LOCAL_SSH_KEY=/absolute/path/to/disposable/key
timeout 90 python3 scripts/qa_stdio.py ./bin/sshmcp
```

若要覆盖全部可选测试，请另配支持 PTY 的本地 SSH 测试账户和虚拟串口。设置 `RUN_LOCAL_MCP_TERMINAL_TEST=1`，使用上面的端口与密钥。设置 `RUN_SSH_INTEGRATION=1` 以及 `SSHMCP_TEST_SSH_HOST`、`SSHMCP_TEST_SSH_PORT`、`SSHMCP_TEST_SSH_USER`、`SSHMCP_TEST_SSH_PASSWORD` 以运行密码认证的会话和交互测试。设置 `RUN_LOCAL_SERIAL_TERMINAL_TEST=1` 和 `SSHMCP_LOCAL_SERIAL_DEVICE` 指向测试伪终端。准备好环境后运行 `go test -race -json -count=3 ./...` 并核对逐项输出。

## 使用边界

文件完整性以单个文件为单位。多文件操作没有整体回滚，强制中断可留下未发布的临时文件。远端缺少安全提交所需的扩展时操作失败。命令文本与终端原始输入不会经过文件路径重写。锁文件需保留，进程结束时由操作系统释放锁。数据库和配置应保存在受保护的本地目录。
