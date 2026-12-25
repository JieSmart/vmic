# Spec 02：零 cgo 音频管线与 DSP 规格

## 1. 统一音频内部格式（`internal/audio/format.go`）

```go
const (
    SampleRate       = 48000 // Hz
    InternalChannels = 1     // Mono
    FrameMs          = 10    // RNNoise & FIFO 帧长
    FrameSamples     = 480   // 48000 * 10ms
    OpusFrameMs      = 20    // Opus & WebRTC RTP 帧长
    OpusFrameSamples = 960   // 2 * FrameSamples
)
```

---

## 2. 发射端音频管线

### 2.1 采集适配（`internal/audio/capture`）
- 封装 MyGo 官方 `plugins/audiocapture` 插件包。
- **实施前强制动作**：编码前直接检查已拉取的 `plugins/audiocapture` 实际导出类型与回调签名，将任意设备回调块（可能是 256 / 512 / 1024 samples 或双声道）在适配层先混成单声道 `float32`，再送入 `Framer`。
- 提供接口：
  ```go
  type InputDevice struct {
      ID        string
      Name      string
      IsDefault bool
  }
  type Capturer interface {
      ListDevices() ([]InputDevice, error)
      Start(deviceID string, onPCM func(monoFloat32 []float32)) error
      Stop() error
  }
  ```

### 2.2 480-Sample FIFO 分帧器（`internal/audio/framer.go`）
- 无论上游一次喂入多少样本，内部环形/切片缓冲严格按 `480` samples 切片触发回调 `onFrame(frame [480]float32)`，禁止越界或丢尾。
- 零额外堆分配（复用预分配缓冲）。

### 2.3 软静音、输入增益与电平计量（`internal/audio/dsp/gain.go`）
- **输入增益**：`0.0` ~ `2.0`（UI 显示 `0%` ~ `200%`）。
- **软静音**：静音时在 5ms（240 samples）内做线性淡出/淡入，避免开关瞬间产生「啪」的直流爆音；静音期间跳过 RNNoise 与 Opus 发送（或发静音帧由 DTX 抑制）。
- **软削波（Soft Limiter）**：增益后对超过 `±0.95` 的样本使用 `tanh` 软限幅，防止数字削波破音。
- **电平计量**：输出 `Peak`（0..1）与 `RMS`（dBFS，范围 `-60..0`），供 UI 以 30fps 节流渲染。

### 2.4 RNNoise 轻量降噪（`internal/audio/dsp/rnnoise.go`）
- 通过 `purego` / `syscall` 加载 `librnnoise`，绑定 `rnnoise_create(nil)`、`rnnoise_process_frame(st, out, in)`、`rnnoise_destroy(st)`。
- **关键缩放约定**：输入前 `sample *= 32768.0`，处理后 `sample /= 32768.0`。
- 返回值 `vadProb float32`（`0.0..1.0`）可直接复用为发射端 **VAD 语音活动概率**。
- **降级策略**：若运行环境未能加载 `librnnoise`，记录告警、自动关闭降噪开关并在 UI 提示不可用，不阻塞主流程。

### 2.5 VAD 静音门限
- 当用户开启 VAD 时，基于 `vadProb`（RNNoise 开启时）或帧能量 dBFS（RNNoise 关闭时）判定语音活动：
  - 阈值默认 `-45 dBFS` 或 `vadProb >= 0.5`。
  - **挂起保持（Hangover）**：语音结束后保持 `200ms`（20 帧）不断流，避免词尾被生硬截断。

### 2.6 Opus 编解码（`internal/audio/dsp/opus.go`）
- 通过 `purego` / `syscall` 加载 `libopus` + `vmic_opus_wrap`（见 Spec 01 §4.1）：
  - `opus_encoder_create(48000, 1, OPUS_APPLICATION_VOIP, &err)`
  - 通过非变参 wrapper 设置：`bitrate = 48000`（默认 48 kbps，可配 32–64 kbps）、`signal = OPUS_SIGNAL_VOICE`、`inband_fec = 1`、`packet_loss_perc = 5`、`dtx = 1`（可选开关）、`complexity = 5`。
  - 编码：`opus_encode_float(enc, pcm960, 960, outBuf, maxBytes)`。
  - 解码：`opus_decode_float(dec, packet, len, pcm960, 960, decodeFEC)`；当 `packet == nil` 时触发 Opus 内置 **PLC**。

---

## 3. 接收端音频管线

### 3.1 自适应 Jitter Buffer（`internal/audio/jitter/buffer.go`）
- **核心职责**：按 RTP `SequenceNumber`（处理 16-bit 回绕）与 `Timestamp`（每 20ms 步进 `960`）重排乱序包，平滑网络抖动。
- **目标水位**：默认 `40ms`（2 个 20ms 包），动态范围 `20ms ~ 120ms`（根据最近 2 秒到达间隔抖动 RFC3550 jitter 自动调整）。
- **DTX 与真实丢包区分（解决 Minor 3）**：
  - 收到带 **RTP Marker 位 = 1** 的包，或 `Timestamp` 增量大于 `Seq增量 * 960` 时，识别为「DTX 静音恢复」，重置期望序列号并直接输出静音，**不误触发 Opus PLC**。
  - 仅在 `Seq` 连续缺失且非静音间隔时触发 PLC（或若下一包已到达且带 FEC，优先用 `decodeFEC=1` 恢复缺失帧）。
- **时钟漂移滞回死区微调（解决 Minor 4）**：
  - 设定目标水位死区 `[target - 15ms, target + 15ms]`。
  - 仅当滑动平均水位**连续超过 3 秒**停留在死区外时，才启动极缓微调：每 `20ms` 帧通过线性/Hermite 插值平滑缩短或拉长 `1` 个样本（±0.1% 变速，人耳无感知），直到水位回到目标值附近即停止。

### 3.2 Output Format Adapter（`internal/audio/playback/adapter.go`，解决 M4）
- 将内部 `48kHz Mono float32` 转换为目标硬件设备要求的格式：
  - **1ch → 2ch 等幅复制**：`out[2*i] = mono[i]; out[2*i+1] = mono[i]`（交错模式），或分别拷贝至 `L`/`R` 平面（非交错模式）。
  - 支持目标位深转换（`float32` / `int16`）与必要时的简易线性重采样（仅当设备拒绝 48kHz 时兜底，正常情况下优先对齐硬件 48kHz）。

### 3.3 主路虚拟声卡 + 独立时钟域耳返（`internal/audio/playback/player.go`，解决 M7）
- **主路（Virtual Mic Sink）**：
  - macOS：通过 `purego` 写入 `libvmic_audio.dylib` 的无锁 Ring Buffer（绑到 `BlackHole 2ch` 的 `AudioDeviceID`）。
  - Windows：通过 `syscall` 调用 WASAPI 绑定 `CABLE Input` 端点，先调用 `IAudioClient::GetMixFormat` 获取格式，事件驱动共享模式写入。
- **支路（Local Monitor / 耳返）**：
  - 默认关闭（`monitorEnabled = false`），UI 首次开启必须弹出防啸叫提醒（「请佩戴耳机后再开启耳返」）。
  - 拥有**完全独立的非阻塞 Ring Buffer**（容量 100ms）、**独立耳返音量（0..100%）** 与**独立输出流**（指向系统默认输出设备）。
  - 若耳返缓冲区满或设备拔出报错，仅静默丢弃耳返帧并自动关闭耳返开关，**严禁阻塞或中断虚拟声卡主路**。

---

## 4. 单元测试验收标准
1. `Framer`：喂入 256、512、1024、质数 337 等非对齐块，校验输出帧长度恒为 480 且拼接后与输入逐样本完全一致。
2. `RNNoise` + `Opus`：生成 440Hz 正弦波 + 白噪声回环测试，验证缩放后无 NaN/爆音、Opus 编码压缩比正常、PLC 丢包恢复不崩溃。
3. `JitterBuffer`：模拟 5% 乱序、5% 丢包、DTX 静音停包 2 秒再恢复、以及 ±0.2% 发送时钟漂移，校验无误判 PLC、水位稳定在目标死区内。
4. `Adapter`：验证 1ch → 2ch 左右声道完全等幅一致。
