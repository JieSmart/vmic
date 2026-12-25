# Spec 05：液态玻璃 Native UI、托盘交互与 i18n 规格

## 1. MyGo 1.0 Native UI 编程规范（强约束）
- 仅使用 MyGo 1.0 写法：`ui.Column().Style(s.Padding(12)).Children(...)`、`ui.Button(...).OnClick(...)`，严禁 pre-1.0 链式样式或 `*ui.Context` 参数。
- 视图函数内禁止裸读 `sig.Get()`；读值仅限绑定闭包、`Memo`、`Effect`、`Watch` 或显式 `sig.Peek()`。
- **跨线程刷新契约**：
  - 主线程初始化时捕获 `c := ui.Current()`。
  - 音频电平更新经原子/互斥变量暂存，由主线程 30fps（`33ms`）节流 ticker 经 `c.Post` 写入 `ui.Signal`；网络统计（RTT/丢包/码率）按 `1Hz` 刷新。
  - 所有动态视图/弹窗注册的 ticker 或订阅均配对 `ui.OnCleanup(...)`。

---

## 2. 状态树（`internal/ui/state.go`）

核心响应式信号（`*ui.Signal[T]`）：
- `Role`（`"sender"` | `"receiver"`）、`ActiveTab`（`"sender"` | `"receiver"` | `"settings"`）
- `ConnState`（`Idle` | `Connecting` | `Connected` | `Reconnecting` | `PendingTakeover`）
- `PeerName`、`RTTMs`、`LossPercent`、`BitrateKbps`
- `Muted`（bool）、`InputGain`（0..200）、`RNNoiseEnabled`、`VADEnabled`
- `MonitorEnabled`、`MonitorVolume`（0..100）、`AutoSwitchMic`
- `LevelPeak`（0..1）、`LevelDB`（-60..0）
- `DriverStatus`（`virtualmic.DriverStatus`）、`LANReceivers`（`[]DiscoveredPeer`）
- `ThemeMode`（`"system"` | `"light"` | `"dark"`）、`Locale`（`"zh-CN"` | `"en-US"`）
- `PendingTakeover`（`*TakeoverPrompt`，含 `RequestID`、`SenderName`、`Source`、`RemainingSec`）

---

## 3. 液态玻璃材质与跨平台降级（`internal/ui/theme.go`）
- 卡片容器：`glass.Glass{Interactive: true}`；相邻按钮组/分段器用 `glass.Group` 融合边缘；滚动内容顶部栏叠加 `glass.ScrollEdge{}.PassThrough()`。
- **无障碍与平台降级**：自动尊重系统「降低透明度 / 提高对比度」设置；Windows 与旧版 macOS 自动走 `plugins/glass` 的 GPU/CPU 自绘磨砂降级渲染，保证文字对比度清晰可读。
- **主题切换**：支持 `system` / `light` / `dark` 三档即时切换（调用 `mygo.Theme.SetSource` 并持久化到 `config.json`）。

---

## 4. 窗口与交互规格

### 4.1 系统托盘与托盘小卡片（`tray_card.go`）
- **尺寸**：约 `320 × 260` DIP，无标题栏液态玻璃浮窗。
- **平台定位与收起（解决 Minor 2）**：
  - macOS：锚定在顶部 MenuBar 托盘图标正下方居中。
  - Windows：锚定在任务栏托盘图标上方，适配多显示器与 DPI 缩放。
  - 双平台均支持窗口失焦（blur）自动隐藏，再次点击托盘图标切换显隐。
- **托盘图标三态**：未连接（灰）、连接中/已连接（正常高亮）、已静音（带斜杠标记）。
- **卡片内容**：当前角色徽章、连接状态与对端名、30fps 水平电平条、延迟/丢包一行简报（如 `24ms · 0.0%`）、**一键静音大按钮**、连接/断开按钮、「展开主窗口」按钮。

### 4.2 完整主窗口（`main_window.go`，约 `520 × 640` DIP）
- **顶栏**：液态玻璃分段器（发射端 / 接收端 / 设置）+ 右侧主题图标按钮 + 语言切换按钮（中 / EN）。
- **发射端视图**：
  - 麦克风下拉选择 + 刷新按钮
  - 实时电平条 + 静音按钮 + 输入增益滑块（`0%–200%`）
  - RNNoise 降噪开关（若库缺失则置灰并显示原因）+ VAD 门限开关
  - 局域网发现设备列表（点击一键填入）+ 连接方式切换（局域网 / 中继房间号 / 离线连接码）+ PIN 输入框 + 连接/断开主按钮
- **接收端视图**：
  - 虚拟声卡健康卡片：就绪显示绿色状态与当前采样率；缺失显示黄色告警 + macOS「一键安装 BlackHole」或 Windows「打开官方下载页 / 选择安装包安装」按钮
  - 本机房间号、PIN（支持一键复制、刷新随机 PIN）与局域网监听地址
  - 开关区：「自动切换并还原系统默认麦克风」、「本机耳返监听（首次开启弹防啸叫提示）」+ 耳返音量滑块
  - 当前已连接发射端卡片（设备名、来源、RTT/丢包/码率）+ 断开按钮 + 离线连接码折叠面板
- **设置视图**：
  - 全局静音热键录制器（默认如 `Cmd+Shift+M` / `Ctrl+Shift+M`，支持清除与修改）
  - 「开机自动启动」与「启动时静默最小化到托盘」开关
  - 「断线自动重连」与「记住上次连接」开关
  - `vmic-relay` 默认地址、访问密钥（Token）及自定义 STUN/TURN 覆盖项

### 4.3 弹窗规格
- **抢占确认弹窗（`takeover_modal.go`）**：收到 `takeover_request` 时置顶弹出并同步发送 OS 系统通知；显示新设备名称、连接来源、`15s` 倒计时进度条与「允许接管 / 拒绝」按钮。
- **耳返防啸叫确认弹窗**：首次打开耳返开关时提示「请先佩戴耳机，外放场景开启耳返会引发强烈啸叫」，用户确认后生效。

---

## 5. 持久化配置 Schema（`PathUserData/config.json`）

```json
{
  "version": 1,
  "client_instance_id": "uuid-v4",
  "role": "receiver",
  "theme": "system",
  "locale": "zh-CN",
  "launch_at_login": false,
  "start_minimized_to_tray": true,
  "global_mute_hotkey": "CmdOrCtrl+Shift+M",
  "auto_reconnect": true,
  "sender": {
    "input_device_id": "",
    "input_gain": 1.0,
    "rnnoise": true,
    "vad": false,
    "opus_bitrate_bps": 48000,
    "opus_dtx": true,
    "last_target_mode": "lan",
    "last_target_addr": "",
    "last_room": ""
  },
  "receiver": {
    "room": "studio-1",
    "pin": "482910",
    "auto_switch_default_mic": true,
    "monitor_volume": 0.5,
    "monitor_warning_acked": false
  },
  "network": {
    "relay_url": "",
    "relay_token": "",
    "custom_stun_urls": ["stun:stun.l.google.com:19302"],
    "custom_turn_url": "",
    "custom_turn_user": "",
    "custom_turn_pass": ""
  }
}
```

---

## 6. 中英双语 i18n 规范
- 使用 MyGo 1.0 ICU 目录维护 `zh-CN` 与 `en-US` 两套文案，所有用户可见文本禁止硬编码中文或英文。
- 每次提交前必须通过 `go tool mygo i18n check -generated`。

---

## 7. 验收标准
1. `ui.NewTester` 无头测试覆盖：角色切换、静音状态联动、抢占弹窗 15s 倒计时自动拒绝、耳返首次弹窗拦截、中英语言切换、主题切换，并校验 `tt.Stats()` 无异常全树高频重绘。
2. `go tool mygo vet` 零错误。
