"""仅在本机验证两条真实 WebRTC 通路，不启动 Minecraft，也不依赖公网 STUN。"""

import argparse
import asyncio
from contextlib import AsyncExitStack
import json
from pathlib import Path
import re
import secrets
import sys

LOCAL = "127.0.0.1"


async def stop(proc, *, force=False):
    if proc.returncode is not None:
        return
    if not force and proc.stdin is not None:
        try:
            proc.stdin.write(b"stop\n")
            await asyncio.wait_for(proc.wait(), 5)
            return
        except (asyncio.TimeoutError, BrokenPipeError, ConnectionResetError):
            pass
    if proc.returncode is None:
        try:
            proc.kill()
        except ProcessLookupError:
            pass
    await proc.wait()


async def launch(stack, path, *args, signal=False):
    proc = await asyncio.create_subprocess_exec(
        str(path.resolve()), *args,
        stdin=asyncio.subprocess.DEVNULL if signal else asyncio.subprocess.PIPE,
        stdout=asyncio.subprocess.PIPE,
        stderr=asyncio.subprocess.STDOUT if signal else asyncio.subprocess.DEVNULL,
    )
    stack.push_async_callback(stop, proc)
    return proc


async def event(proc, expected):
    # 不回显 stdout；room 事件包含临时邀请码。
    raw = await proc.stdout.readline()
    if not raw:
        raise RuntimeError(f"等待 {expected} 时，组件已退出")
    data = json.loads(raw)
    kind = data.get("type")
    if kind != expected:
        raise RuntimeError(f"期待 {expected}，收到 {kind}（{data.get('code', '-')}）")
    return data


def direct_peer(info):
    if info.get("route") not in ("IPv4 UDP · host/host", "IPv6 UDP · host/host") or not info.get("peer"):
        raise RuntimeError("没有拿到非中继的连接信息")
    return info["peer"]


async def transfer(link, length):
    (player_r, player_w), (world_r, world_w) = link
    # 每轮每条通路的数据都不同，覆盖二进制内容、跨帧拼接、串线和反向通路。
    payload = secrets.token_bytes(length)
    player_w.write(payload)
    await player_w.drain()
    received = await world_r.readexactly(length)
    if received != payload:
        raise RuntimeError("模拟世界收到的数据与玩家发送的数据不同")
    world_w.write(received)
    await world_w.drain()
    if await player_r.readexactly(length) != payload:
        raise RuntimeError("玩家收到的回显不完整或顺序错误")


async def verify(stack, args):
    # 信令与模拟游戏都由操作系统分配端口，避免预占再释放造成端口竞争。
    print("1/5 启动本机信令和模拟世界", flush=True)
    signal = await launch(stack, args.signal, "--listen", f"{LOCAL}:0", signal=True)
    line = await signal.stdout.readline()
    match = re.search(rb"listening on 127\.0\.0\.1:(\d+)\s*$", line)
    if not match:
        raise RuntimeError("本机信令启动失败，未取得监听端口")
    endpoint = f"ws://{LOCAL}:{int(match[1])}/ws"
    common = ("--server", endpoint, "--loopback", "--stun=")
    incoming = asyncio.Queue()

    def accept(reader, writer):
        stack.callback(writer.close)
        incoming.put_nowait((reader, writer))

    server = await asyncio.start_server(accept, LOCAL, 0)
    await stack.enter_async_context(server)
    port = server.sockets[0].getsockname()[1]
    host = await launch(stack, args.helper, "host", *common, "--port", str(port))
    invite = (await event(host, "room"))["invite"]

    async def join(code):
        guest = await launch(stack, args.helper, "join", *common, "--invite-stdin")
        guest.stdin.write((code + "\n").encode())
        await guest.stdin.drain()
        return guest

    print("2/5 确认错误邀请码被拒绝", flush=True)
    wrong = ("A" if invite[0] != "A" else "B") + invite[1:]
    denied = await join(wrong)
    if (await event(denied, "error")).get("code") != "invalid_invite" or await denied.wait() == 0:
        raise RuntimeError("错误邀请码未按预期被拒绝")

    print("3/5 建立两条独立直连并发回显", flush=True)
    guests, links, ids = [], [], []
    for _ in range(2):
        guest = await join(invite)
        guests.append(guest)
        client, owner = await asyncio.gather(event(guest, "connected"), event(host, "connected"))
        peer = direct_peer(client)
        if peer in ids or peer != direct_peer(owner):
            raise RuntimeError("房主、好友的连接标识不匹配或发生复用")
        ids.append(peer)
        addr = (await event(guest, "listen"))["address"]
        ip, local_port = addr.rsplit(":", 1)
        if ip != LOCAL:
            raise RuntimeError("好友 TCP 入口未限定在本机")
        player = await asyncio.open_connection(LOCAL, int(local_port))
        stack.callback(player[1].close)
        statuses = await asyncio.gather(event(guest, "playing"), event(host, "playing"))
        if any(info.get("peer") != peer for info in statuses):
            raise RuntimeError("本地游戏接入时，房主或好友标记了错误的连接")
        links.append((player, await incoming.get()))
    await asyncio.gather(transfer(links[0], 131101), transfer(links[1], 98999))

    print("4/5 好友 B 离开，检查 A 仍能玩、B 已清理", flush=True)
    links[1][0][1].close()
    await transfer(links[0], 16403)
    if (await event(host, "disconnected"))["peer"] != ids[1]:
        raise RuntimeError("错误地断开了仍在使用的连接")
    if await links[1][1][0].read(1) != b"":
        raise RuntimeError("离开后仍接收到模拟世界数据")

    print("5/5 关闭信令，确认既有连接能继续传送全新数据", flush=True)
    await stop(signal, force=True)
    await asyncio.gather(event(host, "signal_lost"), event(guests[0], "signal_lost"))
    await transfer(links[0], 65537)


async def main(args):
    async with AsyncExitStack() as stack:
        await asyncio.wait_for(verify(stack, args), 100)
    print("PASS: 错误邀请码、本机双路回显、单人离开、停信令后继续传输；未验证跨网和 Minecraft。")


if __name__ == "__main__":
    for stream in (sys.stdout, sys.stderr):
        if not stream.isatty():
            stream.reconfigure(encoding="utf-8")
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--signal", type=Path, required=True, help="pcl-signal 可执行文件")
    parser.add_argument("--helper", type=Path, required=True, help="pcl-online 可执行文件")
    try:
        asyncio.run(main(parser.parse_args()))
    except asyncio.TimeoutError:
        sys.exit("FAIL: 本机联机测试超时，请查看上面最后一项。")
    except (OSError, EOFError, RuntimeError, ValueError, KeyError) as exc:
        sys.exit(f"FAIL: {exc}")
