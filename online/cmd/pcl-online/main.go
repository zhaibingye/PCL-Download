package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/zhaibingye/PCL-Download/online/internal/bridge"
	"github.com/zhaibingye/PCL-Download/online/internal/peer"
	"github.com/zhaibingye/PCL-Download/online/internal/proto"
)

const defaultSTUN = "stun:stun.cloudflare.com:3478"
const setupTimeout = 25 * time.Second

type event struct {
	Type    string `json:"type"`
	Peer    string `json:"peer,omitempty"`
	Route   string `json:"route,omitempty"`
	Invite  string `json:"invite,omitempty"`
	Address string `json:"address,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

var outputMu sync.Mutex

func emit(e event) {
	outputMu.Lock()
	defer outputMu.Unlock()
	_ = json.NewEncoder(os.Stdout).Encode(e)
}

type userError struct{ code, message string }

func (e userError) Error() string { return e.message }

func main() {
	if err := run(); err != nil {
		var safe userError
		if !errors.As(err, &safe) {
			safe = userError{"internal", "联机处理失败，请重试。"}
		}
		emit(event{Type: "error", Code: safe.code, Message: safe.message})
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) < 2 || (os.Args[1] != "host" && os.Args[1] != "join") {
		return userError{"usage", "用法：pcl-online host|join --server <信令地址> [参数]"}
	}
	host := os.Args[1] == "host"
	fs := flag.NewFlagSet(os.Args[1], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	endpoint := fs.String("server", "", "信令服务器")
	port := fs.Int("port", 0, "本机 Minecraft LAN 端口")
	invite := fs.String("invite", "", "邀请码")
	stdinInvite := fs.Bool("invite-stdin", false, "从标准输入读取邀请码")
	stun := fs.String("stun", defaultSTUN, "STUN 地址；空值或回环测试时禁用")
	loopback := fs.Bool("loopback", false, "允许回环候选，仅供本地测试")
	if err := fs.Parse(os.Args[2:]); err != nil || fs.NArg() != 0 {
		return userError{"usage", "联机启动参数无效。"}
	}
	u, err := url.Parse(*endpoint)
	if err != nil || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" || u.Path != "/ws" {
		return userError{"endpoint", "请输入以 /ws 结尾的信令地址。"}
	}
	ip := net.ParseIP(u.Hostname())
	local := ip != nil && ip.IsLoopback()
	if u.Scheme != "wss" && !(u.Scheme == "ws" && local) {
		return userError{"endpoint", "公网信令须使用 wss://。"}
	}
	if *loopback && !local {
		return userError{"usage", "回环候选仅可用于本机信令测试。"}
	}
	if *stun != "" && !strings.HasPrefix(*stun, "stun:") {
		return userError{"usage", "只允许 STUN，不支持 TURN。"}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	in := bufio.NewScanner(os.Stdin)
	if host {
		if *port < 1 || *port > 65535 || *stdinInvite || *invite != "" {
			return userError{"port", "请输入 Minecraft 显示的 LAN 端口（1–65535）。"}
		}
	} else {
		if *stdinInvite {
			if *invite != "" || !in.Scan() {
				return userError{"invite", "未收到邀请码。"}
			}
			*invite = strings.TrimSpace(in.Text())
		}
		if *port != 0 || len(*invite) < 6 || len(*invite) > 128 || strings.ContainsAny(*invite, " \r\n\t") {
			return userError{"invite", "邀请码格式无效。"}
		}
	}
	go func() {
		for in.Scan() {
			if in.Text() == "stop" {
				break
			}
		}
		cancel()
	}()
	dctx, dcancel := context.WithTimeout(ctx, 10*time.Second)
	c, _, err := websocket.Dial(dctx, u.String(), nil)
	dcancel()
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return userError{"signal_connect", "无法连接信令服务，请检查地址和网络。"}
	}
	defer c.CloseNow()
	c.SetReadLimit(80 << 10)
	if host {
		return runHost(ctx, c, *port, *stun, *loopback)
	}
	return runGuest(ctx, c, *invite, *stun, *loopback)
}

func send(ctx context.Context, c *websocket.Conn, m proto.Message) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return wsjson.Write(ctx, c, m)
}
func recv(ctx context.Context, c *websocket.Conn) (proto.Message, error) {
	var m proto.Message
	err := wsjson.Read(ctx, c, &m)
	return m, err
}
func first(ctx context.Context, c *websocket.Conn, m proto.Message, want string) (proto.Message, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := send(ctx, c, m); err != nil {
		return proto.Message{}, userError{"signal_connect", "无法向信令服务发送请求。"}
	}
	reply, err := recv(ctx, c)
	if err != nil {
		return reply, userError{"signal_connect", "信令服务未返回结果。"}
	}
	if reply.Type == "error" {
		return reply, userError{reply.Code, "建房或加入失败，请检查房间是否已关闭、已满或邀请码无效。"}
	}
	if reply.Type != want {
		return reply, userError{"protocol", "信令服务版本不兼容。"}
	}
	return reply, nil
}

type leg struct {
	cancel  context.CancelFunc
	answers chan string
}

func runHost(ctx context.Context, c *websocket.Conn, port int, stun string, loop bool) error {
	room, err := first(ctx, c, proto.Message{Type: "create"}, "created")
	if err != nil {
		return err
	}
	emit(event{Type: "room", Invite: room.Invite})
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	var mu sync.Mutex
	legs := make(map[string]*leg)
	for {
		msg, err := recv(ctx, c)
		if err != nil {
			if ctx.Err() == nil {
				emit(event{Type: "signal_lost"})
				<-ctx.Done() // signaling must never tear down live P2P sessions
			}
			return nil
		}
		switch msg.Type {
		case "peer_joined":
			mu.Lock()
			if legs[msg.Peer] != nil || len(legs) >= 8 || msg.Peer == "" {
				mu.Unlock()
				continue
			}
			lctx, stop := context.WithCancel(ctx)
			l := &leg{cancel: stop, answers: make(chan string, 1)}
			legs[msg.Peer] = l
			mu.Unlock()
			id := msg.Peer
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer stop()
				defer func() { mu.Lock(); delete(legs, id); mu.Unlock() }()
				hostLeg(lctx, c, id, l, port, stun, loop)
			}()
		case "answer":
			mu.Lock()
			if l := legs[msg.Peer]; l != nil {
				select {
				case l.answers <- msg.SDP:
				default:
				}
			}
			mu.Unlock()
			// peer_left is deliberately not authoritative for the data connection.
		}
	}
}

func waitReady(ctx context.Context, p *peer.Peer) (io.ReadWriteCloser, error) {
	select {
	case ch := <-p.Ready():
		if ch != nil {
			return ch, nil
		}
	case <-p.Done():
	case <-ctx.Done():
	}
	return nil, userError{"direct_failed", "无法直连房主。请更换网络或房主；没有服务器中继。"}
}
func hostLeg(ctx context.Context, c *websocket.Conn, id string, l *leg, port int, stun string, loop bool) {
	connected := false
	defer func() {
		if connected {
			emit(event{Type: "disconnected", Peer: id})
		} else if ctx.Err() == nil {
			emit(event{Type: "error", Peer: id, Code: "direct_failed", Message: "有玩家无法建立直连。"})
		}
	}()
	p, err := peer.New(stun, loop)
	if err != nil {
		return
	}
	defer p.Close()
	setup, stop := context.WithTimeout(ctx, setupTimeout)
	defer stop()
	offer, err := p.Offer(setup)
	if err != nil {
		return
	}
	if err = send(setup, c, proto.Message{Type: "offer", Peer: id, SDP: offer}); err != nil {
		return
	}
	select {
	case answer := <-l.answers:
		if p.SetAnswer(answer) != nil {
			return
		}
	case <-setup.Done():
		return
	}
	ch, err := waitReady(setup, p)
	if err != nil {
		return
	}
	defer ch.Close()
	stop()
	emit(event{Type: "connected", Peer: id, Route: p.Route()})
	connected = true
	// Don't open Minecraft's TCP session until the guest actually joins.
	gameCtx, gameStop := context.WithTimeout(ctx, 2*time.Minute)
	defer gameStop()
	unwatch := context.AfterFunc(gameCtx, func() { _ = p.Close() })
	var marker [16 << 10]byte
	n, err := ch.Read(marker[:])
	unwatch()
	if err != nil || n != 1 || marker[0] != 1 || gameCtx.Err() != nil {
		return
	}
	d := net.Dialer{Timeout: 3 * time.Second}
	game, err := d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		emit(event{Type: "error", Peer: id, Code: "lan_port", Message: "无法连接本机游戏，请确认世界已对局域网开放且端口正确。"})
		return
	}
	emit(event{Type: "playing", Peer: id})
	_ = bridge.Run(ctx, game, ch)
}

func runGuest(ctx context.Context, c *websocket.Conn, invite, stun string, loop bool) error {
	reply, err := first(ctx, c, proto.Message{Type: "join", Invite: invite}, "joined")
	if err != nil {
		return err
	}
	setup, stop := context.WithTimeout(ctx, setupTimeout)
	defer stop()
	offer, err := recv(setup, c)
	if err != nil || offer.Type != "offer" || offer.Peer != reply.Peer {
		return userError{"direct_failed", "未收到房主的直连请求。"}
	}
	p, err := peer.New(stun, loop)
	if err != nil {
		return userError{"direct_failed", "无法初始化直连。"}
	}
	defer p.Close()
	answer, err := p.Answer(setup, offer.SDP)
	if err != nil {
		return userError{"direct_failed", "无法建立直连，未使用中继。"}
	}
	if err = send(setup, c, proto.Message{Type: "answer", Peer: reply.Peer, SDP: answer}); err != nil {
		return userError{"direct_failed", "无法向房主发送直连回复。"}
	}
	ch, err := waitReady(setup, p)
	if err != nil {
		return err
	}
	defer ch.Close()
	stop()
	go func() {
		for {
			if _, err := recv(ctx, c); err != nil {
				if ctx.Err() == nil {
					emit(event{Type: "signal_lost"})
				}
				return
			}
		}
	}()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return userError{"local_listen", "无法打开本地游戏连接端口。"}
	}
	defer ln.Close()
	listenerCtx, listenerStop := context.WithTimeout(ctx, 105*time.Second)
	defer listenerStop()
	unwatch := context.AfterFunc(listenerCtx, func() { _ = ln.Close() })
	defer unwatch()
	go func() {
		select {
		case <-p.Done():
			_ = ln.Close()
		case <-listenerCtx.Done():
		}
	}()
	emit(event{Type: "connected", Peer: reply.Peer, Route: p.Route()})
	emit(event{Type: "listen", Address: ln.Addr().String()})
	defer emit(event{Type: "disconnected", Peer: reply.Peer})
	game, err := ln.Accept()
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return userError{"game_timeout", "游戏没有及时连入，或房主已断开。请重新加入。"}
	}
	defer game.Close()
	_ = ln.Close()
	if n, err := ch.Write([]byte{1}); err != nil || n != 1 {
		return userError{"direct_failed", "与房主的直连已断开。"}
	}
	emit(event{Type: "playing", Peer: reply.Peer})
	if err := bridge.Run(ctx, game, ch); err != nil && ctx.Err() == nil {
		return userError{"game_closed", "联机数据连接已断开。"}
	}
	return nil
}
