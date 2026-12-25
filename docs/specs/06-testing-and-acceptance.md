# Spec 06：测试矩阵、静态校验与验收标准

## 1. 自动化测试矩阵（`go test -race ./...`）

所有纯逻辑、协议、DSP 与无头 UI 测试必须在无硬件依赖的 CI / 本地沙箱中稳定通过：

| 模块 | 测试文件 | 必测场景 |
| :--- | :--- | :--- |
| **FIFO 分帧** | `internal/audio/framer_test.go` | 256 / 512 / 1024 / 337 等非对齐输入块；逐样本无损校验；零多余分配基准测试 |
| **DSP 管线** | `internal/audio/dsp/dsp_test.go` | 增益与软削波防 NaN/溢出；软静音 5ms 淡入淡出无跳变；RNNoise ±32768 缩放回环；Opus 编码/解码与 PLC 丢包恢复；库缺失降级路径 |
| **Jitter Buffer** | `internal/audio/jitter/buffer_test.go` | 乱序重排（含 16-bit Seq 回绕）；5% 随机丢包触发 PLC/FEC；DTX 静音停包 2s 恢复不误触发 PLC；±0.2% 时钟漂移滞回死区调节稳定 |
| **声道适配与耳返** | `internal/audio/playback/adapter_test.go` | Mono → 2ch 交错/非交错 `L=R` 等幅复制；耳返 Ring Buffer 满时非阻塞丢弃且不影响主路写入 |
| **虚拟声卡管理** | `internal/audio/virtualmic/manager_test.go` | `restore_input.json` 崩溃恢复（原 UID 在线还原 vs 离线回退物理设备）；Windows `ErrAutoSwitchUnsupported` 降级分支 |
| **信令与中继** | `internal/relay/server_test.go` | `hello → challenge → join` 正确/错 PIN/过期 nonce/限流；并发抢占（A+B+C 返回 `takeover_busy`）；批准抢占后旧端 60s `revoked` 阻止重连；15s 超时自动拒绝；TURN 动态凭证生成校验 |
| **WebRTC 集成** | `internal/transport/webrtc/peer_test.go` | 本地双 Peer 建连并传输 Opus 音频帧；DataChannel 静音状态同步；离线 Full SDP 压缩/解压建连；Stats 统计非零 |
| **会话与重连** | `internal/session/controller_test.go` | 主动断开/被 `kicked` 不触发重连；网络闪断按 `1s→2s→4s` 指数退避重连；挑战端 `18s` 独立超时 |
| **配置与 i18n** | `internal/config/store_test.go` | 首次启动默认值生成、读写原子落盘、损坏 JSON 容错恢复；中英 ICU 文案完整无缺键 |
| **无头 UI** | `internal/ui/ui_test.go` | 使用 `ui.NewTester` 验证：角色切换、静音联动、抢占弹窗倒计时自动拒绝、耳返首次防啸叫弹窗、主题与语言切换、`tt.Stats()` 渲染预算检查 |

---

## 2. 静态分析与跨平台编译 Gate

每次阶段收口与最终交付必须全部执行并通过：

```sh
# 1. MyGo 1.0 静态分析（含 Native UI 规则检查）
go tool mygo vet

# 2. ICU 双语目录完整性检查
go tool mygo i18n check -generated

# 3. 全量竞态检测单元测试
go test -race ./...

# 4. 零 cgo 全平台编译检查
CGO_ENABLED=0 go build ./cmd/vmic
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/vmic
CGO_ENABLED=0 go build ./cmd/vmic-relay
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/vmic-relay

# 5. macOS 原生动态库依赖检查（无 /opt/homebrew 路径泄漏）
./scripts/check-libs.sh
```

---

## 3. 真机联调验收清单（`PROGRESS.md` 中可标为 Pending Manual Verification）

以下条目涉及物理硬件、系统弹窗或公网真实 NAT，无法在单机无头环境自动覆盖，开发完成后由用户在真机核验：

1. **macOS 接收端闭环**：
   - 未装 BlackHole 时点击 App 内「一键安装」，输入管理员密码后自动重启 `coreaudiod` 并识别就绪。
   - 连接后系统默认输入自动切至 `BlackHole 2ch`，在 Zoom / Chrome / 系统录音机中清晰录到远程语音，且本机扬声器外放正常不受影响。
   - 断开连接或 `kill -9` 强杀重启后，默认麦克风自动恢复为原设备。
2. **Windows 发射/接收闭环**：
   - Windows 作为发射端向 Mac Mini 投麦，局域网端到端延迟体感 < 60ms，RNNoise 降噪与静音热键生效。
   - Windows 作为接收端引导下载并安装 VB-Cable，在 Teams / Discord 中可正常选用 `CABLE Output` 作为麦克风。
3. **公网与复杂 NAT**：
   - 部署 `vmic-relay` Docker 后，跨公网（如手机热点 vs 宽带）通过房间号 + PIN 自动连通，P2P 打洞失败时平滑回落至内置 TURN 中继。
   - 无服务器状态下通过复制粘贴离线连接码成功建立连接。
4. **并发抢占与耳返安全**：
   - 已有发射端 A 在线时，发射端 B 发起连接，接收端置顶弹窗 + 系统通知，允许后 A 停止重连、B 无缝接管。
   - 佩戴耳机开启耳返可清晰监听且调节独立音量；拔掉耳机不导致主路虚拟声卡中断。
