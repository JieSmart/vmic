# VMic 技术架构与详细设计文档（v1.1 审查修订版）

> **开源协议**：本项目采用 **GPL-3.0** 协议开源（或个人自用）。macOS 端合规内置开源的 BlackHole 2ch（GPL-3.0），Windows 端因 VB-Cable 为闭源 Donationware，采用检测 + 引导官方下载/校验安装方式；`libopus` 与 `librnnoise` 均为 BSD-3-Clause，保留版权声明随包分发。

---

## 1. 项目概述

**VMic** 是一款基于 **MyGo 1.0**（`github.com/egoist/mygo`）开发的跨平台虚拟麦克风投射工具，用于将一台电脑（Windows 或 macOS）的麦克风音频低延迟、端到端加密地投射到另一台电脑（macOS 或 Windows），并通过虚拟声卡作为系统级麦克风使用。

### 1.1 核心特性
- **单应用双角色**：桌面客户端内置「发射端（Sender）」与「接收端（Receiver）」两种模式，可随时切换。
- **Go 侧全流程零 cgo**：客户端与自部署中继服务端均保持 `CGO_ENABLED=0`，支持在 macOS 上一条命令交叉编译 `darwin/universal` 与 `windows/amd64`；底层 C 音频库（`libopus`、`librnnoise` 及 macOS 实时音频输出薄封装）预编译为动态库，通过 MyGo 原生 `resources/<os>-<arch>/` 打包并由 `purego` / `syscall` 加载。
- **虚拟声卡 App 内全闭环管理**：macOS 对接 **BlackHole 2ch**（支持内置一键提权安装），Windows 对接 **VB-Cable**（引导官方下载 + 校验提权安装）；检测、定向写入、默认输入切换与崩溃还原、采样率与声道适配均在 App 内完成。
- **端到端实时音频管线**：内部统一 48kHz 单声道处理，首版即内置 **480-sample FIFO 分帧器**、**RNNoise** 轻量降噪、**VAD**、输入增益、**Opus** 编码（FEC + DTX）、自适应 **Jitter Buffer** 与 **Output Format Adapter（单声道 → 双声道映射）**。
- **局域网 + 公网全覆盖**：局域网支持 mDNS 自动发现与手动 `IP:Port` 自签名 `wss://` 直连；公网基于 **WebRTC P2P（ICE/STUN + TURN）**，配套自部署一体化后端 `vmic-relay`（信令 + 内置 TURN）与离线 Full SDP 连接码兜底。
- **液态玻璃 Native UI**：纯 Go MyGo 1.0 Native UI + `plugins/glass`，采用「系统托盘小卡片 + 可展开完整窗口」形态，支持中英双语、浅色/深色/跟随系统主题、全局静音快捷键、开机自启与独立时钟域耳返监听。

---

## 2. Monorepo 仓库结构

遵循 MyGo 1.0 纯 Go Native UI 规范，使用 `mygo.json`（而非 `mygo.config.ts`）和原生 `resources/<os>-<arch>/` 平台资源目录：

```text
vmic/
├── go.mod
├── go.sum
├── mygo.json                       # MyGo 1.0 Native UI 构建、资源打包、签名与权限配置
├── LICENSE                         # GPL-3.0 协议
├── THIRD_PARTY_NOTICES.md          # libopus / librnnoise (BSD-3-Clause) 与 BlackHole 声明
├── DESIGN.md                       # 本文档
├── docs/
│   └── specs/                      # 分模块 Spec 规格文档目录
├── cmd/
│   ├── vmic/
│   │   └── main.go                 # 桌面客户端入口（严格遵循 MyGo 1.0 启动生命周期）
│   └── vmic-relay/
│       └── main.go                 # 自部署一体化后端（WebSocket 信令 + pion/turn）
├── native/
│   └── vmic_audio/                 # 极薄预编译 C 辅助层源码与构建脚本（不参与 Go cgo）
│       ├── opus_wrapper.c          # 非变参 opus_encoder_ctl 定参导出封装
│       ├── coreaudio_out_darwin.c  # macOS CoreAudio HAL 回调 + 无锁 SPSC Ring Buffer
│       └── CMakeLists.txt          # 交叉/多架构编译脚本（含 otool -L 与静态 CRT 检查）
├── resources/                      # MyGo 1.0 原生资源目录（运行时通过 PathResources 定位）
│   ├── darwin-arm64/               # libvmic_audio.dylib, libopus.dylib, librnnoise.dylib, BlackHole2ch.driver
│   ├── darwin-amd64/               # libvmic_audio.dylib, libopus.dylib, librnnoise.dylib, BlackHole2ch.driver
│   └── windows-amd64/              # vmic_opus_wrap.dll, opus.dll, rnnoise.dll
├── internal/
│   ├── audio/
│   │   ├── format.go               # 统一音频格式常量（48kHz, Mono, 10ms/20ms 帧）
│   │   ├── framer.go               # 480-sample FIFO 定长分帧器（适配不同设备回调块大小）
│   │   ├── capture/                # 封装 MyGo plugins/audiocapture（采麦、VAD、电平）
│   │   ├── dsp/
│   │   │   ├── gain.go             # 软静音、输入增益（含软削波）、峰值/RMS 电平
│   │   │   ├── rnnoise.go          # purego 加载 librnnoise（含 ±32768 缩放与 NULL 模型参数）
│   │   │   ├── opus.go             # purego 加载 libopus + 非变参 wrapper（VoIP/FEC/DTX/PLC）
│   │   │   ├── loader_darwin.go    # 基于 PathResources 的 dylib 定位与 dlopen
│   │   │   └── loader_windows.go   # 基于 PathResources 的 dll 定位与 LoadLibrary
│   │   ├── jitter/
│   │   │   └── buffer.go           # 自适应 Jitter Buffer（区分 DTX 与真丢包 + 滞回死区时钟微调）
│   │   ├── playback/
│   │   │   ├── adapter.go          # Output Format Adapter（Mono -> 2ch L=R 等幅复制、交错/非交错）
│   │   │   ├── player.go           # 主路虚拟声卡 + 独立非阻塞耳返支路接口
│   │   │   ├── player_darwin.go    # purego 调用 libvmic_audio.dylib（无锁 Ring Buffer -> HAL）
│   │   │   └── player_windows.go   # syscall 调用 WASAPI（GetMixFormat + 事件驱动共享模式）
│   │   └── virtualmic/
│   │       ├── manager.go          # 虚拟声卡管理接口（检测/安装/切换/还原/对齐）
│   │       ├── manager_darwin.go   # BlackHole 2ch 管理（launchctl kickstart 重启音频服务）
│   │       └── manager_windows.go  # VB-Cable 管理（引导下载 + IPolicyConfig 三 Role 切换与降级）
│   ├── transport/
│   │   ├── webrtc/
│   │   │   ├── peer.go             # pion/webrtc PeerConnection、Opus 轨道、DataChannel
│   │   │   └── stats.go            # RTT、抖动、丢包率、码率实时统计
│   │   ├── signaling/
│   │   │   ├── protocol.go         # 统一 JSON 信令 Schema（两步 challenge-response + epoch）
│   │   │   ├── ws_client.go        # 在线 WebSocket 信令客户端
│   │   │   ├── lan_wss.go          # 局域网直连自签名 WSS 握手端点（防 MITM）
│   │   │   └── offline.go          # 无服务器离线 Full SDP 连接码（GatheringCompletePromise）
│   │   └── discovery/
│   │       └── mdns.go             # 局域网 mDNS (_vmic._tcp) 广播与发现（过滤虚拟网卡）
│   ├── relay/
│   │   ├── server.go               # vmic-relay 房间权威、信令转发、nonce 挑战与 revoked 集合
│   │   └── turn.go                 # 基于 pion/turn 的内置 STUN/TURN 动态凭证服务
│   ├── session/
│   │   ├── controller.go           # 发射端/接收端状态机（带 session_epoch 与 client_instance_id）
│   │   ├── takeover.go             # 权威抢占仲裁、takeover_busy 与双端超时兜底
│   │   └── reconnect.go            # 指数退避断线重连（收到 kicked/revoked 自动停止）
│   ├── config/
│   │   └── store.go                # 持久化配置（PathUserData/config.json）与崩溃恢复标记
│   ├── i18n/
│   │   ├── locales/                # ICU 消息目录（zh-CN / en-US）
│   │   └── i18n.go                 # 运行期中英双语切换
│   └── ui/
│       ├── app.go                  # 窗口编排、托盘管理（双平台锚定/失焦收起）、全局热键
│       ├── theme.go                # 浅色/深色/跟随系统与 Liquid Glass 材质及降级适配
│       ├── tray_card.go            # 托盘液态玻璃紧凑小卡片
│       ├── main_window.go          # 完整主窗口（发射/接收/设置页）
│       ├── takeover_modal.go       # 抢占确认弹窗（15s 倒计时 + 系统通知）
│       └── widgets/                # 电平表、状态徽章、网络指标等复用组件
└── deploy/
    └── vmic-relay/
        ├── Dockerfile              # 多阶段构建极简镜像
        └── docker-compose.yml      # 一键部署配置
```

---

## 3. MyGo 1.0 启动生命周期与平台配置

### 3.1 严格启动顺序（`cmd/vmic/main.go`）
1. **在 `mygo.App.Run()` 之前（仅调用启动安全 API）**：
   - `App.SetName("VMic")`
   - `App.RequestSingleInstanceLock()`（重复启动时唤醒已有窗口）
   - 通过 `App.Path(mygo.PathUserData)` 读取 `config.json`（主题、语言、开机自启标记）
   - `Theme.SetSource(...)` 应用主题偏好
   - `App.SetMenu(...)` 注册 macOS 菜单栏
2. **在 `mygo.App.WhenReady(func() { ... })` 内部**：
   - 通过 `App.Path(mygo.PathResources)` 加载 `libopus`、`librnnoise` 及 macOS `libvmic_audio`
   - 检测虚拟声卡状态，并校验 `PathUserData/restore_input.json`：若上次异常崩溃未还原默认麦克风，检查原设备 UID 是否仍在线（在线则还原，离线则回退至首个可用物理输入设备并清理标记）
   - 初始化系统托盘图标与托盘液态玻璃小卡片；若非「开机静默进托盘」，则显示主窗口
   - 注册全局静音热键（后台可用，同步更新托盘状态）
   - 恢复上次角色模式；如已开启自动重连则尝试重连
3. **退出清理钩子**：
   - 优雅发送断开信令，关闭 WebRTC 连接、音频采集/播放流及耳返流
   - 还原系统默认输入设备并删除 `restore_input.json`

### 3.2 Native UI 并发与信号规范
- 后台 goroutine（音频、WebRTC、网络）**严禁直接写入 `ui.Signal`**。
- 在主线程捕获 `c := ui.Current()`，统一经 `c.Post(...)` 节流刷新（电平条 30fps / 33ms 合并，网络统计 1Hz）。
- 所有动态视图/弹窗注册的 ticker 或订阅均配对 `ui.OnCleanup(...)`。

---

## 4. 音频引擎与零 cgo 管线设计

### 4.1 统一内部规格
- **内部处理规格**：`48000 Hz`、`Mono (1ch)`、`float32`（`[-1.0, 1.0]`）
- **帧长规范**：
  - 采集回调 → **480-sample FIFO 分帧器**（无论底层设备回调 256 / 512 / 1024 samples，均稳定输出 `10ms = 480 samples`）
  - RNNoise 处理帧：`10ms`（`480` samples）
  - Opus 编码 / WebRTC RTP 帧：`20ms`（`960` samples，由两个 10ms 帧拼接）

### 4.2 发射端音频链
```text
plugins/audiocapture (任意设备回调块)
  └─> 480-sample FIFO 分帧器 (稳定输出 10ms = 480 samples)
        └─> 软静音 & 输入增益 (0% ~ 200%, 含软削波防破音)
              └─> RNNoise 降噪 (可开关; 缩放 ×32768 -> rnnoise_process_frame -> ÷32768)
                    └─> 峰值/RMS 电平计算 + VAD 门限 (可开关)
                          └─> 2x10ms 拼帧为 20ms (960 samples)
                                └─> Opus 编码 (VoIP, 32-64kbps, In-band FEC=On, DTX=可选)
                                      └─> pion/webrtc Opus Sample Track
```

### 4.3 接收端音频链（主路 + 独立时钟域耳返）
```text
pion/webrtc RTP Track (Opus 20ms 包)
  └─> 自适应 Jitter Buffer (目标 20~60ms)
        ├─ 正常包          -> Opus 解码 (960 samples)
        ├─ DTX 静音停包    -> 结合 RTP Marker 位与 Seq/Timestamp 跳变识别，输出静音不误触发 PLC
        └─ 真实丢包        -> Opus PLC 或 FEC 恢复
              └─> 时钟漂移微调 (带滞回死区：仅水位持续偏离目标阈值数秒后才以 Hermite/线性插值缓慢调节)
                    └─> 接收端电平计算
                          ├─> 主路：Output Format Adapter (Mono -> 2ch L=R 等幅复制 & 目标格式适配)
                          │     └─> 写入虚拟声卡 (macOS: libvmic_audio 无锁 Ring Buffer -> CoreAudio HAL;
                          │                       Windows: WASAPI 共享模式 GetMixFormat)
                          └─> 支路 (耳返默认关闭，开启前弹窗提示佩戴耳机)：
                                └─> 独立非阻塞 Ring Buffer -> 独立音量滑块 -> 本机默认扬声器/耳机
                                      (耳返异常或拔耳机绝不阻塞虚拟声卡主路)
```

### 4.4 预编译动态库与零 cgo 实时安全方案（B1 方案 A + M2）
- **核心原则（解决 B1）**：绝不通过 `purego.NewCallback` 让 macOS CoreAudio HAL 实时音频线程回调进入 Go runtime（防止 GC STW 导致爆音/死锁）。
- **`native/vmic_audio/` 极薄预编译 C 层**：
  - `coreaudio_out_darwin.c`：在纯 C 中注册 `AURenderCallback` 并维护**无锁 SPSC Ring Buffer**。HAL 实时线程仅做 `memcpy` 读帧（永不锁、永不分配、永不进 Go）；Go 侧仅在普通 goroutine 中通过 `purego` 调用 `vmic_ca_write(handle, pcmPtr, frames)` 写入缓冲区。
  - `opus_wrapper.c`：导出定参辅助函数封装全部 `opus_encoder_ctl` 可变参数调用（`vmic_opus_set_bitrate`、`set_signal`、`set_inband_fec`、`set_packet_loss_perc`、`set_dtx`、`set_complexity`、`reset_state`），彻底消除 ARM64 可变参数 ABI 错位。
  - RNNoise：调用新版 `rnnoise_create(NULL)`、`rnnoise_process_frame`、`rnnoise_destroy`。
- **构建与分发质检**：
  - macOS：所有 `.dylib` 打包进 `resources/darwin-{arm64,amd64}/`，CI 强制执行 `otool -L` 检查禁止依赖 `/opt/homebrew/...`，签名时**从内到外（inside-out）**签名并符合 Hardened Runtime。
  - Windows：`opus.dll`、`rnnoise.dll`、`vmic_opus_wrap.dll` 静态链接 CRT / `libgcc` / `libwinpthread`，避免干净机器报缺失 `vcruntime140.dll`。

---

## 5. 虚拟声卡 App 内全流程管理

### 5.1 macOS：BlackHole 2ch（GPL-3.0 合规内置）
1. **检测**：检查 `/Library/Audio/Plug-Ins/HAL/BlackHole2ch.driver` 存在性并枚举 CoreAudio 设备列表确认在线。
2. **App 内一键安装**：
   - 将官方开源 `BlackHole2ch.driver` 随 `resources/darwin-*/` 打包。
   - 点击「一键安装」先提示将请求管理员密码且系统音频会短暂中断 1–2 秒。
   - 通过管理员提权脚本拷贝至 `/Library/Audio/Plug-Ins/HAL/`、修正权限，并使用现代命令 `launchctl kickstart -kp system/com.apple.audio.coreaudiod` 重启音频守护进程（替代粗暴的 `killall -9`）。
   - 轮询设备列表（上限 5s）直至 `BlackHole 2ch` 就绪。
3. **定向输出**：经 `libvmic_audio.dylib` 绑定 `BlackHole 2ch` 的 `AudioDeviceID`，由 Output Format Adapter 输出 2ch 48kHz 数据，**不影响本机外放/耳机**。
4. **默认输入切换与崩溃还原**：切换前将原 `kAudioHardwarePropertyDefaultInputDevice` 的 UID 写入 `PathUserData/restore_input.json`；断开/退出时还原并删除。异常重启时校验原 UID 是否仍在线，不在线则回退首个可用物理麦克风。
5. **采样率对齐**：启动前将 `BlackHole 2ch` 的 `kAudioDevicePropertyNominalSampleRate` 设为 `48000.0`。

### 5.2 Windows：VB-Cable（引导官方下载 + 校验安装）
1. **检测**：通过 WASAPI `IMMDeviceEnumerator` 枚举 Render 端点 `CABLE Input` 与 Capture 端点 `CABLE Output`。
2. **App 内安装引导（解决 B2 许可证合规）**：
   - 不内置 VB-Cable 安装包。检测缺失时在接收端卡片展示第三方说明与协议提示，提供「打开 VB-Audio 官网下载」按钮，或允许用户选择已下载的安装包由 App 触发 UAC（`ShellExecuteW(..., "runas", ...)`）静默安装并轮询就绪。
3. **定向输出**：绑定 `CABLE Input` 端点 ID，初始化前**必须调用 `IAudioClient::GetMixFormat`** 读取实际声道数/位深/采样率，经 Output Format Adapter 适配后以事件驱动共享模式写入，不干扰系统默认扬声器。
4. **默认录制设备切换与降级（解决 M3）**：
   - 通过 `IPolicyConfig::SetDefaultEndpoint` 同时切换 `eConsole`、`eMultimedia`、`eCommunications` 三个 Role 到 `CABLE Output`，并写 `restore_input.json`。
   - 若未来 Windows 更新导致 `QueryInterface` 失败，优雅降级并在 UI 弹出「一键打开 Windows 声音设置」引导手动切换。

---

## 6. 网络传输、信令协议与自部署后端

### 6.1 连接模式与安全边界
| 场景 | 发现与握手 | 媒体与加密 | 备注 |
| :--- | :--- | :--- | :--- |
| **局域网自动** | mDNS (`_vmic._tcp.local.`) 发现接收端，连其本地**自签名 `wss://`** 握手端口 | WebRTC 局域网直连（禁用 mDNS 混淆，直接交换过滤虚拟网卡后的内网 IP Host Candidate）+ DTLS-SRTP | SDP DTLS Fingerprint 绑定至 PIN 认证数据防 MITM |
| **局域网/专线手动** | 手动输入 `IP:Port` + PIN 连接自签名 `wss://` | WebRTC 直连 + DTLS-SRTP | 兼容 Tailscale / VPN 专线 |
| **公网自动（推荐）** | 双方连入自部署 `vmic-relay`（`wss://`），按「房间号 + PIN」握手 | WebRTC 优先 STUN P2P 打洞，失败自动走内置 TURN 中继 + DTLS-SRTP | 中继仅转发加密 SRTP，无法解密音频 |
| **无服务器离线兜底** | 发射端生成压缩 **Full SDP** Offer 码 → 接收端粘贴生成 Full SDP Answer 码 → 贴回完成连接 | WebRTC STUN 打洞 + DTLS-SRTP | 使用 `webrtc.GatheringCompletePromise(pc)`（3–5s 超时）收集完整候选；UI 明确提示双端对称 NAT 需走 `vmic-relay` |

### 6.2 统一两步挑战-响应信令 Schema（解决 B3）
局域网接收端与公网 `vmic-relay` 严格共用同一套 JSON 协议：

```json
// Step 1: 客户端发起握手，携带实例唯一 ID
{"type": "hello", "room": "studio-1", "role": "receiver|sender", "client_instance_id": "uuid-v4", "device_name": "Jie's Windows", "token": "<可选中继密钥>"}

// Step 2: 权威端返回一次性随机 nonce（单连接绑定，TTL 30s）
{"type": "challenge", "nonce": "<32-byte-hex>", "expires_in": 30}

// Step 3: 客户端计算 HMAC-SHA256(key=pin, msg=room+"|"+role+"|"+nonce) 提交加入
{"type": "join", "room": "studio-1", "role": "sender", "pin_hmac": "<hex>", "sdp_fingerprint_bind": "<可选>"}

// Step 4: 抢占请求（含权威端分配的单调递增 session_epoch）
{"type": "takeover_request", "request_id": "uuid", "epoch": 4, "new_sender_name": "MacBook Pro", "source": "LAN 192.168.1.25 | Relay"}

// Step 5: 抢占决议（超时 15s 默认拒绝；已有抢占进行中时对第三者直接返回 takeover_busy）
{"type": "takeover_decision", "request_id": "uuid", "epoch": 4, "approved": true, "reason": ""}
{"type": "takeover_busy", "retry_after_sec": 5}

// Step 6: WebRTC 信令与状态同步
{"type": "offer|answer", "epoch": 5, "sdp": "..."}
{"type": "ice_candidate", "epoch": 5, "candidate": "..."}
{"type": "state", "epoch": 5, "muted": false, "rnnoise": true, "vad": false}
{"type": "kicked", "epoch": 5, "reason": "replaced_by_new_sender"}
```

### 6.3 权威抢占与防死循环重连状态机（解决 B4）
- **单一权威裁决者**：公网模式以 `vmic-relay` 房间协程为唯一状态权威；局域网直连以接收端为唯一状态权威。所有控制消息均校验单调递增的 `session_epoch`，过期 `epoch` 直接丢弃。
- **并发抢占规则**：
  - `Idle` → 新发射端鉴权通过直接进入 `Connected(A, epoch=N)`。
  - `Connected(A)` 收到新发射端 `B` → 进入 `PendingTakeover(A, B, reqID)` 并通知接收端弹窗（15s 倒计时）。
  - `PendingTakeover(A, B)` 期间若第三个发射端 `C` 接入 → 立即回复 `takeover_busy`，不打断 `B`。
  - 若等待期间 `A` 断线 → 自动放行 `B` 接入。
  - `B` 端独立维护 `15s + 3s` 兜底超时，避免接收端断网导致永久卡死。
- **防旧端死循环抢占**：批准抢占时，权威端立即将旧端的 `client_instance_id` 加入 **60 秒 `revoked` 集合**，同时向 `A` 发送 `kicked`。即便 `A` 闪断漏收 `kicked` 并在 1s 后触发重连，权威端识别其 `client_instance_id` 处于 `revoked` 状态，直接回 `kicked` 强制停止其自动重连。
- **断线自动重连**：仅在非主动断开、非 `kicked` 时触发指数退避（`1s → 2s → 4s → 8s → 15s`）。

### 6.4 自部署一体化后端（`cmd/vmic-relay`）
- 单一 Go 二进制：`./vmic-relay --listen :8443 --turn-port 3478 --public-ip <VPS_IP> --secret <AUTH_SECRET>`。
- **内置能力**：
  - 内存房间表与信令转发（支持 IP 限流、PIN 错误退避、心跳保活、空闲房间回收）。
  - 内置 `pion/turn` STUN/TURN 服务：基于 `--secret` 签发 1 小时有效的短期动态 HMAC 凭证，随信令鉴权成功后下发给客户端，杜绝 TURN 被公网盗用。
  - 配套多阶段 `Dockerfile` 与 `docker-compose.yml`（开放 TCP 信令端口、UDP 3478 及媒体中继端口段 `49152-49252`）。

---

## 7. 液态玻璃（Liquid Glass）UI 与交互设计

### 7.1 视觉与双平台适配
- 基于 MyGo 1.0 Native UI + `plugins/glass`（`glass.Glass{Interactive: true}`、`glass.Group`、`glass.ScrollEdge{}.PassThrough()`），自动适配系统「降低透明度 / 提高对比度」无障碍选项。
- 明确跨平台质感预期：macOS 优先使用原生/GPU 液态玻璃渲染；Windows 走 `plugins/glass` GPU/CPU 自绘磨砂降级方案。
- **主题与语言**：支持「跟随系统 / 浅色 / 深色」三档即时切换；通过 MyGo ICU i18n 目录内置 `zh-CN` / `en-US` 双语并支持运行期切换。

### 7.2 窗口形态与跨平台托盘行为
1. **系统托盘小卡片（约 `320 × 260` DIP）**：
   - **定位与失焦收起**：macOS 锚定在顶部 MenuBar 托盘图标正下方；Windows 锚定在任务栏上方并正确处理多屏 DPI 缩放；均支持点击外部失焦自动收起（blur-to-hide）。
   - **内容**：角色标签、连接状态灯与对端名称、30fps 电平条、RTT/丢包简报、一键静音大按钮、连接/断开按钮、展开主窗口按钮。
2. **完整主窗口（约 `520 × 640` DIP）**：
   - 顶栏玻璃分段器切换「发射端 / 接收端 / 设置」，右侧快捷切换主题与语言。
   - 发射端页、接收端页、设置页完整覆盖设备管理、虚拟声卡健康卡片、RNNoise/VAD/增益、局域网列表、房间号/PIN、离线连接码、全局热键、开机静默自启及中继配置。
3. **抢占确认弹窗**：置顶显示液态玻璃弹窗（含新设备名、来源、15s 倒计时）并同步触发系统通知。

---

## 8. 测试、验证与分阶段实施计划

### 8.1 验证手段
- 静态与构建校验：`go tool mygo vet`、`go tool mygo i18n check -generated`、macOS `otool -L` 检查
- 单元测试：FIFO 分帧器、RNNoise/Opus `purego` 回环编解码、Jitter Buffer（乱序/DTX/真丢包/滞回漂移）、Output Format Adapter、两步 PIN 挑战与抢占状态机、`vmic-relay` 集成测试
- UI 无头测试：`ui.NewTester` 验证模式切换、静音联动、抢占弹窗倒计时与重绘预算（`tt.Stats()`）

### 8.2 实施前验证项
- 阶段 2 开工前直接核查 MyGo `plugins/audiocapture` 源码导出签名与各平台回调块大小，以精确对接 `internal/audio/capture`。

### 8.3 分阶段实施路线
1. **阶段 1：工程骨架与液态玻璃 UI 框架**（`mygo.json`、Monorepo 目录、液态玻璃主窗口与托盘小卡片、中英 i18n、深浅主题、配置持久化、全局热键）
2. **阶段 2：零 cgo 音频引擎与虚拟声卡闭环**（`native/vmic_audio` 预编译库、`purego` 绑定、`plugins/audiocapture` + FIFO 分帧 + RNNoise + Opus、macOS BlackHole & Windows VB-Cable 全流程、独立耳返）
3. **阶段 3：WebRTC 传输与 `vmic-relay` 一体化后端**（`cmd/vmic-relay`、两步挑战-响应信令、LAN `wss://` + mDNS、离线 Full SDP、Jitter Buffer）
4. **阶段 4：抢占、重连与发布打磨**（权威抢占状态机与弹窗、`revoked` 防死循环、指数退避重连、开机静默自启与崩溃恢复、全量测试与双端交叉编译）
