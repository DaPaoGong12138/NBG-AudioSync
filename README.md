# 倪爆根音频同步（NBG AudioSync）

把 Android 手机/平板的声音通过 Wi-Fi 实时送到 Windows 电脑，和游戏声一起混进同一副耳机。适合「电脑跑游戏、手机开 YY/语音」的低内存场景，也可以当作局域网内的通用安卓音频转发工具。

![控制台截图](docs/screenshot.png)

## 功能

- 只发现同一局域网内**开启了无线调试**的 Android 设备，不做网段扫描
- 在网页控制台里输入 6 位配对码完成首次配对
- 多台设备可同时同步，每台设备独立音量/静音
- 全局选择电脑输出设备（耳机 / 扬声器 / 虚拟声卡），不影响游戏等其他程序
- UI 关闭后守护进程继续跑，只保留音频同步所需的内存；双击桌面快捷方式重新打开
- **系统托盘常驻**：图标在右下角，能直接看出程序是否在运行；悬停显示同步台数，右键可打开控制台 / 停止全部同步 / 退出
- 低占用：Go 守护进程 + 内嵌网页 UI，不用 Electron / WebView2 / 浏览器内核
- 支持 Android 11+；Android 13+ 使用 `playback` 捕获 YY 等通话音频

## 环境要求

- Windows 11 x64（Windows 10 未完整测试）
- Android 11 及以上，设备与电脑在同一个路由器下
- `adb` 和 `scrcpy` 在 PATH 中。推荐用 Scoop：

```powershell
scoop install android-clt scrcpy
```

- **可选**：Python 3.10+。只影响「电脑输出设备路由」和「每设备音量」两个功能；不装也能正常同步音频（走系统默认输出）。安装脚本会自动创建 venv 并安装 `pycaw` / `winappaudiorouter`。

## 安装

1. 在 [Releases](../../releases/latest) 下载 `nbg-audiosync-*-windows-x64.zip`
2. 解压后双击 `install.cmd`（或右键 `install.ps1` → 用 PowerShell 运行）
3. 桌面会出现「音频同步控制台」快捷方式，双击打开浏览器 UI

安装位置：`%LOCALAPPDATA%\Programs\AudioLink`，不需要管理员权限，也不会创建开机自启项。

## 使用

1. 手机/平板连 Wi-Fi，打开 **设置 → 开发者选项 → 无线调试**（开发者选项需要先连点「版本号」7 次）。
2. 打开「音频同步控制台」，设备会在几秒内出现在列表里。
3. **首次配对**：
   - 在设备上点「无线调试 → 使用配对码配对设备」，保持弹窗打开；
   - 电脑 UI 点「配对设备」，出现 `IP:端口` 后输入 6 位配对码。
4. 点设备卡片上的「开始同步」。可以同时开启多台设备。
5. 顶部「电脑输出」选择同步声走哪个输出设备；每台设备卡片里的滑块只调该设备的同步音量。
6. 关闭浏览器标签不会停止同步；双击桌面快捷方式重新打开 UI。点「退出」才会停止所有同步并退出后台。
7. 右下角系统托盘常驻图标：左键打开控制台；右键可「停止全部同步」或「退出」。新图标可能默认藏在任务栏的 `^` 溢出区，拖到任务栏固定即可。

### 常见现象

- 开关 YY 麦克风时声音会短暂卡一下：Android 在通话/媒体路由之间切换，属正常。
- 设备重启后无线调试会关闭，需要手动重新打开；重新打开后应用会自动发现并恢复同步。
- 电脑重启后如果设备全部离线：应用连续 3 次扫描看不到任何设备时会自动重启一次 adb server 恢复 mDNS；仍不行就重开一次设备的无线调试。
- 如果 UI 里看不到设备：检查是否同一子网、路由器是否开了 AP 隔离、手机是否开着 VPN/Tailscale；mDNS 是链路本地组播，不跨网段。

## 原理

```
浏览器 UI ──HTTP(127.0.0.1)──▶ Go 守护进程
                              ├─ adb mDNS 发现 + 配对
                              ├─ 每台设备两个 scrcpy lane
                              │    playback : YY/通话/回放音频
                              │    output   : 媒体/系统音频
                              ├─ pycaw 按 PID 调每设备音量
                              └─ winappaudiorouter 按 PID 路由到指定输出
```

- 两个 lane 都输出到 Windows 默认设备，由 Windows 混音；所以游戏声和语音声能同时进耳机。
- 两个 lane 使用 `--no-window` 静默运行，不会为每台设备弹出 scrcpy 显示窗口。
- 选择非默认输出时，按 scrcpy 进程 PID 做 per-app 路由，不改变系统默认设备，不影响游戏音量。
- UI 只监听 `127.0.0.1`，配对码不会写入日志或配置。

## 限制

- **不支持单应用采集**：stock scrcpy 没有按 App/UID 过滤；Android 的单应用采集需要额外写 MediaProjection 助手 App，而且 YY 这类 `USAGE_VOICE_COMMUNICATION` 音频本身就被系统排除。当前做的是「全部设备声音」。
- Android 11–12 上 `playback` 源不可用，会自动降级为 `output` + `voice-call-downlink`，通话音频能否抓到取决于设备/应用。
- 输出路由使用 Windows 未公开的 per-app 路由接口（EarTrumpet/Volume Mixer 同款），系统大版本更新后可能失效；失效时会自动退回系统默认并在 UI 提示。
- v1 的输出设备是**全局**的，所有同步设备走同一个输出；每设备独立输出是后续计划。
- 部分 App 可以选择退出 Android 的 playback capture，这类 App 的音频不会被抓到。

## 从源码构建

```powershell
go build -trimpath -ldflags "-s -w -H windowsgui" -o dist\AudioLink.exe .\cmd\audiolink
```

然后把 `dist\AudioLink.exe`、`tools\audiorouter_helper.py`、`scripts\install.ps1` 放进同一个发布目录，或直接用仓库里的 `scripts\install.ps1` 安装。

目录：

```
cmd/audiolink         入口、单实例、浏览器打开
internal/app          设备状态、发现、配对、API、生命周期
internal/discovery    adb mDNS / devices / getprop / pair
internal/stream       scrcpy 双 lane、PID 跟踪、退避重启
internal/audio        输出设备枚举、会话音量、路由 helper
internal/webui        内嵌 HTML/CSS/JS
tools/                Python 音频 helper
scripts/              安装脚本
```

## 安全

- 控制台只绑定 `127.0.0.1`，不监听局域网
- 校验 Host/Origin，写操作要求 `application/json`
- 配对码只通过 stdin 传给 `adb pair`，不落盘、不进日志
- 不上传任何数据到云端

## License

MIT © 2026 倪爆根

依赖与致谢：scrcpy（Apache-2.0）、Android platform-tools、pycaw、winappaudiorouter。
