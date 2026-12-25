# VMic

跨平台（**macOS + Windows**）低延迟、端到端加密（WebRTC DTLS-SRTP）的虚拟麦克风投射工具，包含双角色桌面客户端（`cmd/vmic`）与自托管一体化信令 + TURN 中继服务端（`cmd/vmic-relay`）。

## 特性概览

- **零 cgo 跨平台架构**：全仓 `CGO_ENABLED=0`，基于 **MyGo 1.0**（macOS Tahoe Liquid Glass 原生 UI）+ **Pion WebRTC v4 / TURN v5 / mDNS v2** + `purego`/COM 动态绑定（Opus 48kHz VoIP + RNNoise）。
- **双角色单应用**：同一客户端支持 **发射端（Sender）** 与 **接收端（Receiver）**，支持 macOS BlackHole 2ch 一键安装与 Windows VB-Cable 引导安装，并具备异常退出默认麦克风自动恢复。
- **多种连接路径**：局域网自动发现（mDNS）、局域网/VPN 手动连接、自托管公网中继（WebSocket `/signal` + 内置 TURN）、以及无服务器离线连接码。
- **自托管一体化中继**：单二进制 / Distroless 多架构 Docker 镜像（`linux/amd64`, `linux/arm64`），支持共享密钥 TURN REST 短期凭据、房间 6 位 PIN 双步 HMAC 认证、抢占仲裁与内置 `--healthcheck`。

## 快速开始

### 本地开发与测试

```bash
# 检查国际化词条与 MyGo 静态检查
go tool mygo i18n check -generated
go tool mygo vet .

# 运行竞态单测（零 cgo）
CGO_ENABLED=0 go test -race ./...

# 启动桌面端开发模式
go tool mygo dev
```

### 构建客户端与服务端

```bash
# 构建 macOS Universal (.app + .dmg)
go tool mygo build -platform darwin/universal -o build

# 构建 Windows amd64 (VMic.exe + DLLs + NSIS 安装包)
go tool mygo build -platform windows/amd64 -o build

# 构建一体化中继服务端
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o build/vmic-relay ./cmd/vmic-relay
```

### Docker 部署中继服务端

```bash
cd deploy/vmic-relay
cp .env.example .env
# 编辑 .env 设置 PUBLIC_IP 与 RELAY_SECRET
docker compose up -d
```

也可直接拉取 GitHub Container Registry 自动构建的多架构镜像运行：

```bash
docker run -d --name vmic-relay --restart unless-stopped \
  -p 8443:8443/tcp \
  -p 3478:3478/udp \
  -p 49152-49252:49152-49252/udp \
  ghcr.io/jiesmart/vmic-relay:latest \
  --listen=:8443 \
  --turn-port=3478 \
  --public-ip=<你的公网IP> \
  --secret=<你的共享密钥> \
  --relay-port-min=49152 \
  --relay-port-max=49252
```

### 端口与防火墙开放清单

#### 1. 公网中继服务端（`vmic-relay`，云服务器安全组 / 防火墙入站）

| 端口 | 协议 | 默认参数 | 用途与说明 |
| :--- | :---: | :--- | :--- |
| **`8443`**（或反代 **`443`**） | **TCP** | `--listen=:8443` | WebSocket 信令（`/signal`）与健康检查（`/healthz`）。建议前挂 Nginx/Caddy/Traefik 终结 TLS（`wss://`）并加 `--trust-proxy`，或直接传入 `--tls-cert`/`--tls-key` |
| **`3478`** | **UDP** | `--turn-port=3478` | 内置 STUN / TURN 信令与分配入口（仅 `--no-turn` 时可不开放） |
| **`49152–49252`** | **UDP** | `--relay-port-min/max` | TURN 媒体中继转发端口段，防火墙与 Docker 映射范围必须与启动参数完全一致（仅 `--no-turn` 时可不开放） |

#### 2. 局域网直连模式（桌面客户端本机防火墙）

| 端口 | 协议 | 用途与说明 |
| :--- | :---: | :--- |
| **`8471`** | **TCP** | 接收端内置局域网信令服务（`wss://`） |
| **`5353`** | **UDP** | 局域网 mDNS 自动发现（`_vmic._tcp.local.`，组播 `224.0.0.251`） |
| **系统随机高位端口** | **UDP** | WebRTC 点对点 DTLS-SRTP 音频媒体传输（若两侧处于同局域网或 Tailscale/VPN，需放行双向 UDP） |

## GitHub Actions 自动化构建

- **CI（`.github/workflows/ci.yml`）**：每次推送 `main` 或提 PR 时自动执行 i18n 校验、`mygo vet`、`go test -race ./...`、全平台交叉编译校验，并构建多架构 `vmic-relay` Docker 镜像（推送至 `main` 时同步发布 `ghcr.io/<owner>/vmic-relay:main`）。
- **Release（`.github/workflows/release.yml`）**：推送 `v*` 标签或手动触发 `workflow_dispatch` 时，自动构建并发布：
  - macOS Universal 安装镜像（`vmic-<version>.dmg`）
  - Windows x64 安装程序（`vmic-setup-<version>-amd64.exe`）与绿色便携包（`.zip`）
  - 全平台 `vmic-relay` 静态服务端压缩包（Linux/macOS/Windows, amd64/arm64）与 `SHA256SUMS.txt`
  - 多架构 Docker 镜像（`ghcr.io/<owner>/vmic-relay:<version>` & `:latest`）

## 许可证

本项目采用 **GPL-3.0-or-later** 许可协议，详见 [LICENSE](LICENSE) 与 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
