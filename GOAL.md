# GOAL.md — VMic 无人监管全自动实现总牵头规范

> 本文档是 **VMic** 项目的最高执行蓝图（Master Coordinator）。任何自动化开发 Agent 接手本仓库后，应以本文档为唯一总入口，按阶段自主完成全部设计落地、编码、自测、静态分析与跨平台构建，**无需人工逐步干预**。

---

## 1. 终极目标（North Star）

在当前仓库（Monorepo）中完整交付两个可编译、可测试、可发布的产物：
1. **`cmd/vmic`（桌面客户端）**：基于 **MyGo 1.0** 纯 Go Native UI（液态玻璃风格）的跨平台桌面应用，单应用同时内置「发射端（Sender）」与「接收端（Receiver）」双模式，支持 macOS（Apple Silicon + Intel）与 Windows（amd64）。
2. **`cmd/vmic-relay`（自部署一体化后端）**：单二进制 + Docker 镜像，一条命令同时提供 WebSocket 信令服务与内置 `pion/turn` STUN/TURN 公网穿透中继。

---

## 2. 规范索引（按依赖顺序阅读）

开始任何阶段的编码前，**必须**先完整阅读 `DESIGN.md` 与对应模块的 Spec：

| 顺序 | 文档路径 | 职责边界 |
| :--- | :--- | :--- |
| 0 | `DESIGN.md` | 架构总览与审查修订基准（v1.1） |
| 1 | `docs/specs/01-project-and-build.md` | Monorepo 脚手架、`mygo.json`、原生 C 薄库构建、GPL-3.0 与第三方合规 |
| 2 | `docs/specs/02-audio-pipeline.md` | 零 cgo 音频管线、480-sample FIFO、RNNoise / Opus `purego` 绑定、Jitter Buffer、Mono→2ch Adapter、独立耳返 |
| 3 | `docs/specs/03-virtual-mic-drivers.md` | macOS BlackHole 2ch 与 Windows VB-Cable 的检测、安装/引导、定向输出、默认麦切换与崩溃恢复 |
| 4 | `docs/specs/04-signaling-webrtc-relay.md` | 两步挑战-响应信令、权威抢占状态机、断线重连、LAN 自签名 `wss://` + mDNS、离线 Full SDP、`vmic-relay` |
| 5 | `docs/specs/05-ui-ux-and-i18n.md` | MyGo 1.0 Native UI 信号树、液态玻璃 `plugins/glass`、托盘小卡片与主窗口、热键、中英 i18n、`config.json` |
| 6 | `docs/specs/06-testing-and-acceptance.md` | 单元测试矩阵、`ui.NewTester` 无头测试、静态检查、交叉编译验证与验收清单 |

---

## 3. 不可妥协的硬性红线（Non-Negotiable Constraints）

任何实现若违反以下任一条，视为 **Gate 失败**，必须立即修复：

1. **Go 侧绝对零 cgo**：`CGO_ENABLED=0` 为默认且唯一支持的 Go 构建方式。严禁在 Go 源码中出现 `import "C"`。
2. **MyGo 1.0 纯 Go Native UI 规范**：
   - 使用 `mygo.json`（禁止 `mygo.config.ts` / Bun / WebView 前端）。
   - 严禁使用 pre-1.0 废弃 API（无 `*ui.Context` 参数、无链式 `.Padding()`、无 `if btn.Clicked()`）。
   - 严禁在后台 goroutine 直接写入 `ui.Signal`，必须通过主线程捕获的 `c := ui.Current(); c.Post(...)`。
   - 严格遵守 `main()` 启动顺序：运行时依赖 API（窗口、托盘、热键、对话框、主题查询）只能在 `mygo.App.WhenReady` 内调用。
3. **实时音频线程零 Go 回调（B1）**：macOS CoreAudio `AURenderCallback` 必须运行在预编译纯 C 库（`libvmic_audio.dylib`）+ 无锁 SPSC Ring Buffer 中，严禁通过 `purego.NewCallback` 让 OS 实时音频线程进入 Go runtime。
4. **许可证合规（B2）**：仓库采用 **GPL-3.0**。macOS 可在 `resources/` 内置 BlackHole 2ch（GPL-3.0）；Windows **严禁**内置 VB-Cable 安装包，必须走检测 + 引导官方下载/用户选择本地包提权安装。`libopus` 与 `librnnoise`（BSD-3-Clause）须在 `THIRD_PARTY_NOTICES.md` 保留声明。
5. **安全与协议完整（B3 + B4）**：
   - 局域网与公网均强制使用两步挑战-响应（`hello → challenge(nonce) → join(HMAC-SHA256)`）与 WebRTC DTLS-SRTP。
   - 抢占状态机必须具备单一权威端、单调递增 `session_epoch`、`takeover_busy` 并发拒绝、60s `revoked` `client_instance_id` 防重连死循环，以及挑战端 `15s+3s` 超时。
6. **声道与耳返隔离（M4 + M7）**：接收端必须经 Output Format Adapter 输出双声道（`L=R=mono`）；耳返默认关闭且走独立非阻塞 Ring Buffer，绝不阻塞虚拟声卡主路。

---

## 4. 无人监管执行协议（Autonomous Execution Loop）

执行 Agent 在整个开发周期中遵循以下自主循环：

1. **初始化进度账本**：在仓库根目录创建并持续更新 `PROGRESS.md`（按阶段与任务项使用 `- [ ]` / `- [/]` / `- [x]` 标记，并在每次 Gate 通过后记录验证命令输出摘要）。
2. **先探测环境，再写代码**：
   - 运行 `go version`、`go tool mygo doctor`（或初始化 MyGo 1.0 CLI）、检查 `cmake`/`clang` 是否可用以构建 `native/vmic_audio/`。
   - 在阶段 2 动工前，先直接检查已拉取的 MyGo 官方 `plugins/audiocapture` 真实 Go 源码签名，确保 `internal/audio/capture` 零猜测对接。
3. **严格按阶段推进（Phase Gate 制度）**：只有当前阶段所有单元测试、静态检查与构建命令全部 **PASS**，才允许进入下一阶段。
4. **自主决策权与阻塞兜底**：
   - 遇到细微命名、布局间距、内部辅助函数拆分等实现细节，**自行按 Spec 最佳实践决策，不中断询问**。
   - 遇到外部环境限制（例如：当前运行在 macOS 上无法直接实机跑 Windows WASAPI 硬件测试，或缺少 Apple Developer 证书无法做正式公证）：
     1. 必须确保 Windows 代码在 `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...` 与纯逻辑单元测试上 100% 编译通过且测试通过；
     2. 将需真机/证书验证的条目明确记录到 `PROGRESS.md` 的 `## Pending Manual Verification` 小节，然后**继续推进后续无阻塞任务，绝不中途停摆**。

---

## 5. 分阶段 Gate 路线图

### Phase 1：工程骨架、配置与液态玻璃 UI 框架
- **依据 Spec**：`01-project-and-build.md`、`05-ui-ux-and-i18n.md`
- **交付物**：
  - `go.mod`、`mygo.json`、`LICENSE`（GPL-3.0）、`THIRD_PARTY_NOTICES.md`
  - 完整 Monorepo 目录结构与各模块接口桩（Stub/Mock）
  - `internal/config`（`PathUserData/config.json` + `restore_input.json`）
  - `internal/i18n`（`zh-CN` / `en-US` ICU 目录与运行期切换）
  - `internal/ui`（液态玻璃主窗口三页、托盘小卡片、抢占弹窗、耳返警告弹窗、主题三档切换、全局静音热键）
- **Exit Gate（必须全绿）**：
  - `go tool mygo vet`
  - `go tool mygo i18n check -generated`
  - `go test ./internal/config/... ./internal/i18n/... ./internal/ui/...`（含 `ui.NewTester` 无头测试）
  - `CGO_ENABLED=0 go build ./cmd/vmic` 与 `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/vmic`

### Phase 2：零 cgo 音频引擎、C 薄库与虚拟声卡闭环
- **依据 Spec**：`01-project-and-build.md`、`02-audio-pipeline.md`、`03-virtual-mic-drivers.md`
- **交付物**：
  - `native/vmic_audio/`（`opus_wrapper.c`、`coreaudio_out_darwin.c`、`CMakeLists.txt`）及预编译产物放入 `resources/<os>-<arch>/`
  - `internal/audio/framer.go`（480-sample FIFO）、`internal/audio/capture`（对接 `plugins/audiocapture`）
  - `internal/audio/dsp`（增益/软削波、RNNoise `purego`、Opus `purego`）
  - `internal/audio/jitter`（DTX 识别 + PLC + 滞回死区时钟漂移微调）
  - `internal/audio/playback`（Output Format Adapter、macOS 无锁 Ring Buffer 播放、Windows WASAPI 播放、独立非阻塞耳返）
  - `internal/audio/virtualmic`（macOS BlackHole 检测/提权安装/`launchctl kickstart`/默认麦切换恢复；Windows VB-Cable 检测/引导安装/`IPolicyConfig` 三 Role 切换与降级）
- **Exit Gate（必须全绿）**：
  - macOS 动态库通过 `otool -L` 检查（无 `/opt/homebrew/` 依赖）
  - `go test -race ./internal/audio/...`（含 FIFO、RNNoise/Opus 回环、Jitter 乱序/DTX/丢包/漂移、Mono→2ch Adapter 测试）
  - `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./internal/audio/...`

### Phase 3：WebRTC 传输、局域网发现与 `vmic-relay` 一体化后端
- **依据 Spec**：`04-signaling-webrtc-relay.md`
- **交付物**：
  - `cmd/vmic-relay` + `internal/relay`（WebSocket 房间权威 + 两步 `hello/challenge/join` + 60s `revoked` 集合 + 内置 `pion/turn` 1h 动态凭证）
  - `deploy/vmic-relay/Dockerfile` 与 `docker-compose.yml`
  - `internal/transport/signaling`（在线 WS、局域网自签名 `wss://` + Fingerprint 绑定、离线 Full SDP `GatheringCompletePromise`）
  - `internal/transport/discovery`（mDNS `_vmic._tcp` 广播/发现，过滤虚拟网卡）
  - `internal/transport/webrtc`（`pion/webrtc` Opus 轨道、DataChannel 控制面、RTT/丢包/码率统计）
- **Exit Gate（必须全绿）**：
  - `go test -race ./internal/relay/... ./internal/transport/...`（含本地回环 WebRTC 音频收发集成测试、挑战-响应安全测试、离线 Full SDP 编解码测试）
  - `CGO_ENABLED=0 go build ./cmd/vmic-relay` 与 `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/vmic-relay`

### Phase 4：状态机串联、抢占重连与双端构建收口
- **依据 Spec**：`04-signaling-webrtc-relay.md`、`05-ui-ux-and-i18n.md`、`06-testing-and-acceptance.md`
- **交付物**：
  - `internal/session`（双角色状态机、`session_epoch` 抢占仲裁、`takeover_busy`、指数退避重连）
  - 全链路串联：`UI ↔ Session ↔ Audio ↔ Transport ↔ VirtualMic`
  - 开机静默自启、崩溃默认麦恢复、抢占置顶弹窗 + 系统通知
- **Exit Gate（必须全绿）**：
  - `go tool mygo vet`
  - `go tool mygo i18n check -generated`
  - `go test -race ./...`
  - `go tool mygo build -platform darwin/universal,windows/amd64`（若本机缺单平台工具链，至少确保 `CGO_ENABLED=0` 双端 `go build` 与当前宿主 `mygo build` 全绿）
  - 更新 `PROGRESS.md` 为最终完成态

---

## 6. 最终完成定义（Definition of Done）

当且仅当以下条件全部满足时，任务宣告完成：
1. `DESIGN.md` 与 `docs/specs/01..06` 中的所有功能需求与审查红线（B1–B4、M1–M7、Minor 1–5）均已代码落地。
2. 全仓库 `go test -race ./...`、`go tool mygo vet`、`go tool mygo i18n check -generated` 零报错。
3. `cmd/vmic`（macOS & Windows）与 `cmd/vmic-relay`（macOS & Linux）在 `CGO_ENABLED=0` 下均可成功编译打包。
4. `PROGRESS.md` 如实记录所有已完成项、测试结果摘要，以及仅剩硬件/签名凭据类的 `Pending Manual Verification` 清单。
