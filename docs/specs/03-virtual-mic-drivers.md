# Spec 03：跨平台虚拟声卡管理规格

## 1. 统一抽象接口（`internal/audio/virtualmic/manager.go`）

```go
type DriverStatus struct {
    Installed      bool
    DriverName     string // "BlackHole 2ch" 或 "VB-Cable"
    RenderDeviceID string // 写入目标：BlackHole 2ch / CABLE Input
    CaptureDeviceID string // 系统麦克风侧：BlackHole 2ch / CABLE Output
    SampleRateHz   float64
    CanAutoInstall bool   // macOS: true; Windows: false (引导下载或选择本地包)
}

type Manager interface {
    Detect() (DriverStatus, error)
    Install(localInstallerPath string) error // macOS 忽略参数用内置包；Windows 可传用户已下载安装包路径
    OpenDownloadPage() error                 // Windows 引导跳转 VB-Audio 官网
    AlignSampleRate(deviceID string, targetHz float64) error
    SwitchDefaultInput(captureDeviceID string) (prevDeviceID string, err error)
    RestoreDefaultInput(prevDeviceID string) error
    RecoverIfNeeded(stateFilePath string) error // 启动时检查上次异常崩溃遗留
}
```

---

## 2. macOS 实现：BlackHole 2ch（`manager_darwin.go`）

### 2.1 检测
- 检查 `/Library/Audio/Plug-Ins/HAL/BlackHole2ch.driver` 目录是否存在。
- 通过 `purego` 调用 `CoreAudio.framework` 的 `AudioObjectGetPropertyData`（`kAudioHardwarePropertyDevices`），遍历设备名称与 UID，匹配包含 `BlackHole 2ch` 的设备，记录其 `AudioDeviceID` 与当前 `kAudioDevicePropertyNominalSampleRate`。

### 2.2 App 内一键安装（GPL-3.0 合规内置）
1. 源驱动路径：`filepath.Join(mygo.App.Path(mygo.PathResources), "BlackHole2ch.driver")`（若打包未包含则提示用户或从官方 Release 下载 + SHA-256 校验）。
2. UI 层先弹出确认框：说明将请求系统管理员密码，且重启系统音频服务会让当前声音短暂中断 1–2 秒。
3. 构造最小权限 shell 命令并通过 `osascript` 提权执行：
   ```sh
   rm -rf /Library/Audio/Plug-Ins/HAL/BlackHole2ch.driver && \
   cp -R "<src>/BlackHole2ch.driver" /Library/Audio/Plug-Ins/HAL/ && \
   chown -R root:wheel /Library/Audio/Plug-Ins/HAL/BlackHole2ch.driver && \
   chmod -R 755 /Library/Audio/Plug-Ins/HAL/BlackHole2ch.driver && \
   launchctl kickstart -kp system/com.apple.audio.coreaudiod
   ```
   （使用现代 `launchctl kickstart -kp` 替代 `killall -9`。）
4. 轮询 `Detect()`（每 250ms 一次，最长 5 秒），直到 `Installed == true`。

### 2.3 采样率对齐与默认输入切换
- **对齐采样率**：若 `SampleRateHz != 48000`，调用 `AudioObjectSetPropertyData` 设置 `kAudioDevicePropertyNominalSampleRate = 48000.0`。
- **切换默认输入**：
  1. 先读取当前 `kAudioHardwarePropertyDefaultInputDevice` 及其持久 `kAudioDevicePropertyDeviceUID`。
  2. 若当前默认输入**不是** BlackHole，将 `{previous_uid, previous_name, switched_at}` 原子写入 `PathUserData/restore_input.json`。
  3. 调用 `AudioObjectSetPropertyData` 将 `kAudioHardwarePropertyDefaultInputDevice` 设为 BlackHole 的 `AudioDeviceID`。
- **还原与崩溃恢复**：
  - 正常断开或 App 退出时，读取 `restore_input.json`，按 UID 查找对应 `AudioDeviceID`：
    - 若原设备仍在线 → 切换回该设备；
    - 若原设备已离线（如蓝牙耳机已断开）→ 回退切换至首个可用的非虚拟物理输入设备（如内建麦克风）。
  - 还原完成后删除 `restore_input.json`。

---

## 3. Windows 实现：VB-Cable（`manager_windows.go`）

### 3.1 检测
- 通过 `syscall` 调用 COM / WASAPI `IMMDeviceEnumerator::EnumAudioEndpoints`：
  - Render 端点匹配 `CABLE Input (VB-Audio Virtual Cable)` → `RenderDeviceID`
  - Capture 端点匹配 `CABLE Output (VB-Audio Virtual Cable)` → `CaptureDeviceID`
- 仅当两个端点均存在且状态为 `DEVICE_STATE_ACTIVE` 时判定 `Installed = true`。

### 3.2 安装引导（解决 B2 许可证合规）
- **严禁**将 VB-Cable 安装包内置进 VMic 分发包。
- 检测缺失时，UI 展示第三方闭源软件说明，提供两个入口：
  1. **打开官方下载页**：调用系统浏览器打开 `https://vb-audio.com/Cable/`。
  2. **选择已下载的安装包由 App 提权安装**：用户选中解压后的 `VBCABLE_Setup_x64.exe`（或由 App 校验），通过 `ShellExecuteW(0, "runas", exePath, "-i -h", ...)` 触发 UAC 提权安装，完成后轮询 `Detect()`（最长 10 秒）。

### 3.3 默认录制设备切换与降级（解决 M3）
- 通过 Windows COM `IPolicyConfig`（CLSID `{870af99c-171d-4f9e-af0d-e63df40c2bc9}`，IID `{f8679f50-850a-41cf-9c72-430f290290c8}`）调用 `SetDefaultEndpoint(captureDeviceID, role)`，**同时覆盖全部三个 Role**：
  - `eConsole (0)`
  - `eMultimedia (1)`
  - `eCommunications (2)`（确保 Zoom / Teams / Discord 等通讯软件自动切换）
- 同样使用 `PathUserData/restore_input.json` 记录原默认录制设备 ID，断开/退出/崩溃重启时自动还原（原设备离线则回退首个可用物理麦克风）。
- **优雅降级**：若 `CoCreateInstance` 或 `QueryInterface` 在未来 Windows 版本上失败，返回明确错误类型 `ErrAutoSwitchUnsupported`，UI 不报错崩溃，而是弹出横幅提示并附带「打开 Windows 声音设置（`ms-settings:sound`）」按钮。

---

## 4. 验收标准
1. macOS：`Detect()` 可正确识别已装/未装状态；崩溃恢复单元测试覆盖「原 UID 在线还原」与「原 UID 离线回退物理设备」两条分支。
2. Windows：`GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./internal/audio/virtualmic/...` 编译零错误；`ErrAutoSwitchUnsupported` 降级路径有单元测试覆盖。
