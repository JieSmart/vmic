# Spec 01：工程骨架、MyGo 1.0 配置与原生 C 辅助库构建

## 1. 目标与边界
定义 VMic Monorepo 的初始化方式、`mygo.json` 规范、预编译动态库（`native/vmic_audio`、`libopus`、`librnnoise`）的零 cgo 构建与质检标准，以及 GPL-3.0 开源与第三方组件合规要求。

---

## 2. 工具链与初始化要求
- **Go 版本**：Go 1.27+（MyGo 1.0 要求），全程 `CGO_ENABLED=0`。
- **MyGo CLI**：作为 Go tool 固定在 `go.mod` 中，通过 `go tool mygo <cmd>` 执行（禁止全局 `bunx mygo`）。
- **构建产物**：
  - 客户端：`./cmd/vmic` → `VMic.app`（macOS universal）、`VMic.exe`（Windows amd64）
  - 中继服务端：`./cmd/vmic-relay` → 独立静态 Go 二进制（`darwin` / `linux/amd64` / `linux/arm64`）

---

## 3. `mygo.json` 规范（Pure-Go Native UI）

不使用 `mygo.config.ts`。根目录提供 `mygo.json`，包含以下核心配置项（实际字段名以 `go tool mygo doctor` / 当前 MyGo 1.0 Schema 为准，并通过 `go tool mygo vet` 校验）：

```json
{
  "name": "VMic",
  "identifier": "dev.jiesmart.vmic",
  "version": "0.1.0",
  "entry": "./cmd/vmic",
  "template": "native",
  "resources": "./resources",
  "macos": {
    "infoPlist": {
      "NSMicrophoneUsageDescription": "VMic 需要访问您的麦克风以将音频投射到目标设备。",
      "NSLocalNetworkUsageDescription": "VMic 需要访问本地网络以自动发现局域网内的接收端设备。",
      "NSBonjourServices": ["_vmic._tcp"]
    },
    "hardenedRuntime": true
  },
  "windows": {
    "installDirName": "VMic",
    "displayName": "VMic"
  },
  "linux": {
    "webview": false
  }
}
```

### 资源目录布局（MyGo 1.0 原生机制）
运行时统一通过 `mygo.App.Path(mygo.PathResources)` 读取，开发模式回退到仓库 `./resources/<goos>-<goarch>/`：

```text
resources/
├── darwin-arm64/
│   ├── libvmic_audio.dylib      # CoreAudio HAL 无锁输出 + Opus 非变参封装
│   ├── libopus.dylib            # BSD-3-Clause
│   ├── librnnoise.dylib         # BSD-3-Clause
│   └── BlackHole2ch.driver/     # GPL-3.0 官方预编译驱动（可选下载脚本拉取，不强行入 Git）
├── darwin-amd64/
│   ├── libvmic_audio.dylib
│   ├── libopus.dylib
│   ├── librnnoise.dylib
│   └── BlackHole2ch.driver/
└── windows-amd64/
    ├── vmic_opus_wrap.dll       # Opus 非变参封装（静态链接 CRT/winpthread）
    ├── opus.dll                 # 静态链接 CRT
    └── rnnoise.dll              # 静态链接 CRT
```

---

## 4. `native/vmic_audio/` 预编译 C 辅助层规范

本目录仅由 CMake / Clang / MinGW 离线构建为 `.dylib` / `.dll` 产物放入 `resources/`，**不参与 Go 编译期 cgo**。

### 4.1 `opus_wrapper.c`（全平台导出符号）
消除 ARM64 上 `purego` 调用 C 可变参数函数 `opus_encoder_ctl` 的 ABI 风险，导出以下定参 C ABI（`extern "C"` + `VMIC_EXPORT`）：

```c
int32_t vmic_opus_set_bitrate(void* enc, int32_t bitrate_bps);
int32_t vmic_opus_set_signal(void* enc, int32_t signal);          // OPUS_SIGNAL_VOICE = 3001
int32_t vmic_opus_set_inband_fec(void* enc, int32_t enabled);     // 0 or 1
int32_t vmic_opus_set_packet_loss_perc(void* enc, int32_t perc);  // 0..100
int32_t vmic_opus_set_dtx(void* enc, int32_t enabled);            // 0 or 1
int32_t vmic_opus_set_complexity(void* enc, int32_t complexity);  // 0..10
int32_t vmic_opus_encoder_reset(void* enc);
int32_t vmic_opus_decoder_reset(void* dec);
```

### 4.2 `coreaudio_out_darwin.c`（仅 macOS）
彻底隔离 CoreAudio HAL 实时音频线程与 Go runtime（解决 B1 方案 A）：

```c
typedef struct vmic_ca_player vmic_ca_player_t;

// 按指定 AudioDeviceID（如 BlackHole 2ch 或默认输出设备）打开输出流
// sample_rate=48000, channels=2, ring_capacity_frames=9600 (200ms)
vmic_ca_player_t* vmic_ca_create(uint32_t device_id, double sample_rate, uint32_t channels, uint32_t ring_capacity_frames);

int32_t vmic_ca_start(vmic_ca_player_t* p);
int32_t vmic_ca_stop(vmic_ca_player_t* p);
void    vmic_ca_destroy(vmic_ca_player_t* p);

// Go 侧普通 goroutine 调用：向无锁 SPSC Ring Buffer 写入交错 float32 帧
// 返回实际写入帧数（队列满时不阻塞，丢弃多余帧并累加 overrun 计数）
uint32_t vmic_ca_write(vmic_ca_player_t* p, const float* interleaved_pcm, uint32_t frames);

// 查询当前队列可读帧数与欠载/过载计数（用于 Jitter/统计）
uint32_t vmic_ca_buffered_frames(vmic_ca_player_t* p);
uint64_t vmic_ca_underrun_count(vmic_ca_player_t* p);
```

**硬性实时约束**：`AURenderCallback` 内部只能使用 C11 `_Atomic` 读/写索引与 `memcpy`/`memset`（欠载时填零静音），严禁 `malloc`/`free`/锁/日志/任何 Go 回调。

### 4.3 构建后强制质检脚本（`scripts/check-libs.sh`）
- **macOS**：
  - 对 `resources/darwin-*/*.dylib` 执行 `otool -L`，断言**不包含** `/opt/homebrew/`、`/usr/local/` 或构建机绝对路径；相互引用一律使用 `@loader_path/<name>.dylib`。
  - 发布打包时按 **inside-out** 顺序签名：先签 `resources/darwin-*/*.dylib`，再签主二进制与 `.app` bundle。
- **Windows**：
  - `opus.dll`、`rnnoise.dll`、`vmic_opus_wrap.dll` 必须静态链接运行库（`-static-libgcc -static-libstdc++ -Wl,-Bstatic -lwinpthread` 或 MSVC `/MT`），确保仅依赖系统自带 `KERNEL32.dll` / `ucrtbase.dll`。

---

## 5. 许可证与第三方合规清单
- 根目录 `LICENSE`：完整 **GNU General Public License v3.0** 文本。
- 根目录 `THIRD_PARTY_NOTICES.md`：
  - `libopus` — BSD-3-Clause（附完整版权声明）
  - `librnnoise` — BSD-3-Clause（附完整版权声明）
  - `BlackHole 2ch` — GPL-3.0（标明原始作者 Existential Audio Inc. 与上游仓库，不冒用其商标）
  - `VB-Cable` — 明确注明**不随本软件分发**，由用户自行从 VB-Audio 官网获取。

---

## 6. 验收标准
1. `go tool mygo vet` 通过，零 pre-1.0 告警。
2. `CGO_ENABLED=0 go build ./cmd/vmic`、`GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/vmic` 与 `CGO_ENABLED=0 go build ./cmd/vmic-relay` 全部成功。
3. `scripts/check-libs.sh` 对已生成的 `.dylib` 返回退出码 0。
