# remoterun

加密 TCP 远程执行 / 文件传输 / 端口转发工具，面向 AI 与脚本调用。一个二进制、一个 JSON 配置文件。

- **server** 跑在被控主机上，监听 TCP；
- **client** 在 AI / 操作侧，主动拨号，一次操作一条连接；
- 控制消息走加密的 CTRL 帧（紧凑 JSON-RPC），文件与转发数据走 DATA 帧（裸字节，不经过 base64）；
- 仅支持 Windows 与 Linux，`CGO_ENABLED=0` 可交叉编译。

```
本地 CLI                                   被控主机
remoterun client -c c.json -t dev exec ...  ──TCP + AES 加密帧──▶  remoterun server -c s.json
```

## 安全说明

加密原语照着参考实现（`D:\file\python\recon` / `frit`）复刻：`SHA-256(psk)[:16]` → AES-128-ECB + PKCS#7，帧格式 `[2B 密文长度][密文]`，无 IV、无 nonce、无 MAC。

这意味着：相同的 16 字节明文块会产生相同密文块（可被流量分析）、整帧可重放、完整性只靠填充校验和 16 位帧类型常量的"认证"。**它只适合在可信网络或隧道内使用**。对外暴露时请叠加 WireGuard / SSH 隧道，并配合：

- `settings.root`：把文件操作限制在一个目录内；
- `settings.forward_allow`：限制端口转发目标；
- `settings.max_connections` 与超时；
- 足够长的随机 `psk`（≥ 16 字节，建议 32+）。

服务端按设计可以执行任意命令、读写任意路径，等同于把 shell 交给持有 `psk` 的人。

## 构建

```powershell
go build -o bin/remoterun.exe ./cmd/remoterun
go vet ./... ; go test ./...
```

零第三方依赖，只用 Go 标准库。源码同时支持 Linux（平台相关代码在 `*_windows.go` / `*_other.go`），需要时交叉编译即可，但本项目当前只产出 Windows 二进制。

## 配置

配置只从 `-c` 指定的 JSON 文件读取，不读环境变量。

`server.json`：

```json
{
  "listen": "tcp://0.0.0.0:40000",
  "psk": "change-this-shared-secret",
  "debug": false,
  "settings": {
    "default_timeout": 60,
    "max_timeout": 3600,
    "max_output_bytes": 2097152,
    "max_transfer_bytes": 1073741824,
    "max_connections": 16,
    "root": "",
    "shell": "auto",
    "forward_allow": []
  }
}
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `listen` | 必填 | `tcp://host:port`；`host` 可为 `0.0.0.0`、`::`；测试可用端口 `0` |
| `psk` | 必填 | 共享密钥，两侧一致 |
| `settings.default_timeout` | 60 | exec 未指定超时时的秒数 |
| `settings.max_timeout` | 3600 | exec 超时上限，超过会被截断 |
| `settings.max_output_bytes` | 2 MiB | stdout / stderr 各自的上限，超出截断 |
| `settings.max_transfer_bytes` | 1 GiB | 单文件上传/下载上限 |
| `settings.max_connections` | 16 | 并发连接上限，超出直接拒绝 |
| `settings.root` | `""` | 非空时，所有文件操作与传输都被限制在该目录内 |
| `settings.shell` | `"auto"` | 默认 shell：`auto`(Windows: pwsh→powershell→cmd，Linux: bash→sh)、`pwsh`、`powershell`、`cmd`、`bash`、`sh`、绝对路径 |
| `settings.forward_allow` | `[]` | 端口转发白名单；空 = 允许全部。规则形如 `10.0.0.5:80`、`*:443`、`db:*` |

`client.json`：

```json
{
  "servers": [
    {"tag": "dev", "address": "tcp://10.0.0.5:40000", "psk": "change-this-shared-secret"},
    {"tag": "home", "address": "tcp://192.168.1.20:40000", "psk": "another-secret"}
  ],
  "debug": false,
  "settings": {"timeout_seconds": 120, "chunk_size": 61440, "output": "text"}
}
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `servers[].tag` | 必填 | 唯一标识，用 `-t` 选择 |
| `servers[].address` | 必填 | `tcp://host:port` |
| `servers[].psk` | 必填 | 与该服务端一致的共享密钥 |
| `settings.timeout_seconds` | 120 | 单次 RPC（连接、握手、info/exec/fs 等）的超时 |
| `settings.chunk_size` | 61440 | 传输分块大小，1024..65513 |
| `settings.output` | `"text"` | `text` 或 `json`；等价于每个动作的 `--json` |

## 用法

```powershell
remoterun server -c configs/server.json
```

客户端动作（`-c` 与 `-t` 必须写在动作之前）：

```powershell
# 主机标识（系统 / 架构 / 主机名），不显示 tag 与地址
remoterun client -c configs/client.json -t local info

# 同步执行命令，退出码即远端退出码
remoterun client -c configs/client.json -t local exec -- "uname -a"
remoterun client -c configs/client.json -t local exec --cwd /srv/app --timeout 300 -- "make test"
remoterun client -c configs/client.json -t local exec --stdin "y`n" -- "your-interactive-script"

# 文件（只提供 put / get；目标目录不存在会自动创建）
remoterun client -c configs/client.json -t local put .\build.zip /srv/app/build.zip
remoterun client -c configs/client.json -t local get /srv/logs/app.log .\app.log --resume

# 端口转发：本地 127.0.0.1:8080 → 服务端视角的 10.0.0.9:80
remoterun client -c configs/client.json -t local fwd --listen 127.0.0.1:8080 10.0.0.9:80
```

给 AI / 程序解析时加 `--json`（或在配置里设 `"output": "json"`），stdout 只有一个 JSON 对象：

```powershell
remoterun client -c configs/client.json -t local info --json
remoterun client -c configs/client.json -t local exec --json -- "echo hi"
```

> `--json` 是动作自己的参数，必须放在动作名之后、位置参数之前。

退出码：

| 码 | 含义 |
|---|---|
| 0 | 成功 |
| 1 | 连接失败、远端返回错误、传输校验失败 |
| 2 | 用法错误 / 配置错误 / 未知 tag |
| 远端退出码 | `exec` 直接返回远端进程退出码（启动失败 127，超时 124） |
| 130 | 被 Ctrl-C 中断 |

`fwd` 启动后会把监听地址打印到 stdout（`--listen 127.0.0.1:0` 可让系统选端口），Ctrl-C 退出。

### 传输语义

- 上传：服务端写到目标目录的 `.<name>.part`，客户端边发边算 SHA-256，`upload.finish` 时服务端校验大小与哈希、`fsync`、再原子改名；失败或断线会删除 `.part`。
- 下载：客户端写 `<local>.part`，服务端预先算出整文件 SHA-256，客户端收完校验后原子改名。
- `--resume`：上传由服务端返回已有 `.part` 的大小，下载由客户端把本地 `.part` 的大小作为起点；前缀参与哈希，最终仍做整文件校验。
- 路径是**服务端本机视角**的路径，不做跨平台转换。

## 协议摘要

一条加密帧：

```
[2B BE 密文长度][AES-128-ECB(PKCS#7([2B BE 帧类型][payload]))]
```

- 帧类型：`0x66F0` CTRL（紧凑 JSON）、`0x04EB` DATA（`[4B BE stream id][裸字节]`，零长字节 = 半关闭）。
- 明文帧上限 65519 字节，因此 DATA 的裸字节上限 65513。
- 信封：`{"type":"req","id":N,"method":...,"params":{...}}` → `{"type":"res","id":N,"ok":true,"result":{...}}` 或 `{"type":"res","id":N,"ok":false,"error":{"code":...,"message":...}}`。
- 首帧必须是 `hello`（带协议版本），版本不符即断开。
- 流 id：客户端分配奇数，服务端分配偶数；每条连接同一时刻只有一个流（`fwd` 的每条被转发连接独立建连），保留 4 字节头便于扩展。
- 方法：`hello`、`ping`、`host_info`、`exec`、`upload.begin/finish/abort`、`download.begin/start/finish/abort`、`fwd.connect/close`。
- 下载是两阶段的：`download.begin` 返回 id 与文件元信息，客户端装好落盘 sink 后发 `download.start`，服务端才开始推 DATA，避免竞态。

## 目录

```
cmd/remoterun/       入口
internal/app/        CLI 解析与输出
internal/config/     JSON 配置加载与校验
internal/secure/     AES-128-ECB + PKCS#7（testdata 含 Python 参考实现生成的已知向量）
internal/wire/       明文帧、加密连接、RPC 与 DATA 流
internal/exec/       子进程执行、限量捕获、树杀、Windows 编码解码
internal/server/     监听、方法分发、传输、端口转发
internal/client/     拨号、类型化调用、传输、端口转发
internal/e2e/        真 socket 端到端测试
configs/             server.example.json / client.example.json
```

## 测试

```powershell
go test ./...
```

- `internal/secure`：PKCS#7 边界、往返、篡改、以及与 Python 参考实现逐字节比对的已知向量；
- `internal/wire`：分帧、上限、DATA/EOF、RPC、关闭竞态；
- `internal/exec`：echo、退出码、stdin、超时杀进程、截断；
- `internal/e2e`：真监听端口跑 info / exec / 3 MiB 双向往返 + 双边续传 / 端口转发 / 路径沙箱。

Windows 与 Linux 的差异集中在 `*_windows.go` / `*_other.go`：shell 发现、进程树终止（`taskkill /T /F` vs `setpgid+killpg`）、Windows 输出解码（UTF-8 优先，失败时走 `MultiByteToWideChar(CP_OEMCP)` 解 GBK/CP936）。
