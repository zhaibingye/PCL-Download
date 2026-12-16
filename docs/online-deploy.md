# PCL-Download 多人直连 · 测试版部署

**玩家只用 Windows 包。** 只有提供房间服务的人才需要 Linux 包。联机页内置 `wss://pcl2.yeranshuanghua.top/ws`。也可以填可信的自建信令服务器，房主和好友须使用同一个地址。

## Windows 玩家

1. 用压缩包旁边的 `.sha256` 文件核对下载，在 PowerShell 中运行 `Get-FileHash .\PCL-Download-online-win-x64.zip -Algorithm SHA256`。完整解压到独立、可信的目录，保留 `PCL-Download.exe` 和 `pcl-online.exe` 在同一目录。需要 Windows x64 和 .NET Framework 4.8，不需要另装 Go、虚拟网卡或游戏 Mod。
2. 启动同一版本的 Minecraft Java 版，保持 PCL 运行。房主在单人世界中「对局域网开放」，在 PCL 联机页确认房间服务地址并填写**游戏显示的端口**，创建房间。不要填写其他本地服务端口。
3. 好友在 PCL 填写同一服务地址及房主分享的 16 位邀请码。收到 `127.0.0.1:端口` 后尽快在游戏内用「多人游戏 → 直接连接」。该地址仅在好友自己的电脑有效，且一次只供一次 TCP 连接使用。不要添加到服务器列表，列表探测可能先用掉连接；超时或掉线请重新加入。
4. 如果启动器设置为启动游戏后自动退出，请先改成保留启动器。关房会断开当前连接。网络无法打通时更换网络或房主；这里没有「切换中继」按钮，也不建议关闭防火墙。

直接修改地址框只影响本次启动器运行；点「保存为默认」才会跨重启保留。「恢复内置默认」只清掉自定义默认，不会删除内置服务器。地址框支持只填域名，自动补成 `wss://域名/ws`。

**信任边界**：直连会向对端透露网络地址。邀请码是入房凭据，只发给可信好友。信令服务能看到协商信息和连接地址；只使用自己或可信方运营的服务。不要公开包含邀请码或完整 SDP 的截图和日志。默认分支的发布构建会注入并校验微软应用 ID 与 CurseForge API Key；其他分支和 PR 的测试包使用公开占位配置，不保证相应功能可用。

## Linux x86-64：单实例房间服务

校验包后以非特权用户运行。下例让服务只监听本机，不要把 3010 或游戏端口对外开放。

```sh
sha256sum -c pcl-signal-linux-amd64.tar.gz.sha256
mkdir pcl-signal-test
tar -xzf pcl-signal-linux-amd64.tar.gz -C pcl-signal-test
cd pcl-signal-test
./pcl-signal --listen 127.0.0.1:3010
```

另开终端运行 `curl -fsS http://127.0.0.1:3010/healthz`，应返回 `ok`。这只验证进程存活，不代表 WebSocket 握手或打洞成功。常驻服务可交给 systemd，指定无特权账户、固定的可执行文件绝对路径及 `Restart=on-failure`。

### 用 Caddy 提供 WSS

先将自己的域名解析到服务器，保证证书签发及续期需要的端口可用（常规配置为 TCP 80/443）。将下例的域名替换为真实域名，在同机 Caddy 的配置中增加独立站点：

```caddyfile
rooms.example.com {
    handle /ws {
        reverse_proxy 127.0.0.1:3010
    }
    handle {
        respond 404
    }
}
```

Caddy 自动处理 WebSocket 升级。启动器填写 `wss://rooms.example.com/ws`，不加查询参数、邀请码或尾斜杠。明文 `ws://127.0.0.1:3010/ws` 只用于同一台电脑的本地调试。此接口面向原生启动器，不接受浏览器的 Origin 请求头。

- **Cloudflare 可选**：先用直连域名跑通，再按需启用普通橙云、WebSockets 和严格的源站 TLS 校验。信令路径不缓存，不设置需要浏览器交互的挑战。没有必要用 Spectrum、TURN 或代理游戏端口。反代升级、超时或重启可能断开信令，不应破坏已建立的游戏通道。
- **容量与访问控制**：默认每进程最多 128 间房、512 条信令连接，每房最多 8 位好友。房间有效期 2 小时；进程内存不持久化，重启不会恢复房间。不要在没有共享房间状态的多个后端间轮询。服务没有账号系统，知道地址的人都能申请建房；公开前在可信入口按来源限速，限制并发并监测异常创建，不能把邀请码当作服务端准入控制。
- **断线与隐私**：信令中断后，已连通的会话应能继续；旧房间不能保证再接纳新人。需要新玩家时由房主协调重建房间。不要把 WebSocket 消息体、网络地址、凭据或邀请码写入公开日志。

## 验证没有游戏中继

服务只交换建房、入房、单次 SDP 协商、成员状态和心跳信息。玩家端通过 STUN 获取候选地址，直接用 UDP 建立 WebRTC 数据通道；默认 STUN 为 `stun:stun.cloudflare.com:3478`，不是玩家的游戏流量转发服务。Pion 的间接依赖里出现 TURN 包名不等于运行时启用了 TURN。

1. 检查每位玩家实际选中的 ICE 候选对，均不得为 relay；记录 IPv4 / IPv6 和直连状态。
2. 在专用测试服务上比较相同时长的空闲与大量加载新区块阶段，信令流量不能随着游戏流量持续增长。专用 systemd 服务可启用 `IPAccounting=yes`，用 `systemctl show pcl-signal -p IPIngressBytes -p IPEgressBytes` 记录前后差值；内核不支持时改用反代连接统计。不要把数据不可用误记为零流量。
3. 停止测试信令服务，确认两个已连接的好友仍能正常移动、聊天和加载新区块，且新玩家不能入房。完成[三机实测](online-acceptance.md)才算通过，不用本机演练代替真实打洞。

## 从源码生成测试包

GitHub Actions 工作流 `Online` 只生成工件，不部署或发布 Release。默认分支的 Windows 构建从仓库 Secrets 注入微软应用 ID 与 CurseForge API Key，并检查最终 ZIP 内的启动器确实包含正确值；验证失败不会上传 Windows 工件。其他分支和 PR 不读取这两项 Secrets。它直接使用仓库中已有的 Help.zip。请按同一提交选择 Windows 和 Linux 工件，解开 Actions 下载的外层 ZIP 后再校验内层压缩包。构建成功不代表已经完成三机实测。

本地打包需要 Python 3.10+、Go（版本至少满足 online/go.mod）和可下载依赖的环境。从仓库根目录执行：

```sh
python3 scripts/online/package.py linux
```

在 Windows 上使用已配备 MSBuild 和 .NET Framework 4.8 开发工具的开发者 PowerShell，使用干净工作树，确保没有遗留的私有凭据源文件：

```powershell
git submodule update --init --recursive
dotnet restore PCLCS/PCLCS.csproj
msbuild "Plain Craft Launcher 2/Plain Craft Launcher 2.vbproj" -p:Configuration=Release -verbosity:minimal -nologo
python scripts/online/package.py windows --launcher "Plain Craft Launcher 2/obj/Release/Plain Craft Launcher 2.exe"
```

产物在 `bin/online`，可用 `--out` 改目录。脚本只打包指定启动器，不会移除已编译进去的凭据。勿拿旧版或其他来源的启动器替代本次构建。Windows 和 Linux 分包，内附各自的校验清单及 Go 依赖许可。分发时保留 PCL 原作者龙腾猫跃署名、[赞助入口](https://meloong.com/afd/a/LTCat)及仓库 LICENCE；本项目为第三方修改版，不是官方 PCL。

参考：[Caddy 反向代理](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy) · [Cloudflare WebSockets](https://developers.cloudflare.com/network/websockets/) · [STUN 地址](https://developers.cloudflare.com/realtime/turn/)。
