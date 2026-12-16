# 本机双路冒烟测试

需要 Python 3.10+（只用标准库）和当前系统能运行的两个 Go 可执行文件。它们应来自本仓库同一次构建。以下命令从仓库根目录执行，不要把生产地址、密钥或邀请码传给脚本。

Windows PowerShell：

```powershell
go -C online build -o "$env:TEMP\pcl-signal.exe" ./cmd/pcl-signal
go -C online build -o "$env:TEMP\pcl-online.exe" ./cmd/pcl-online
python online/smoke/loopback.py --signal "$env:TEMP\pcl-signal.exe" --helper "$env:TEMP\pcl-online.exe"
```

Linux / macOS：

```sh
out="$(mktemp -d)"
go -C online build -o "$out/pcl-signal" ./cmd/pcl-signal
go -C online build -o "$out/pcl-online" ./cmd/pcl-online
python3 online/smoke/loopback.py --signal "$out/pcl-signal" --helper "$out/pcl-online"
```

脚本只用本机信令，禁用外部 STUN，允许回环候选；不会启动 PCL 或 Minecraft。它会在临时端口启动本机信令服务和模拟世界，先确认错误邀请码被拒绝，再让两位好友与房主建立独立的 UDP 直连；两条链路并发发送不同的跨帧二进制数据并逐字节核对回显。B 主动断开游戏 TCP 后，A 仍须能交换数据；随后停止信令进程，在双方报告信令断线后再生成新数据，验证 A 的既有连接。

总验证超时 100 秒，结束时清理脚本拉起的子进程。成功输出 `PASS` 并退出 0。若失败，记录最后一步及错误码即可，不要公开原始事件、邀请码或 SDP。这里只能证明本机模拟通路；[三台 Windows 跨网和原版游戏验收](../../docs/online-acceptance.md)必须另做。
