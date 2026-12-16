// Package signalserver 只协调建房与一次性 SDP 交换。游戏连接属于各端的 PCL，
// 信令断开或房间过期时服务端既不接管游戏流量，也无权终止已经建立的直连。
package signalserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/zhaibingye/PCL-Download/online/internal/proto"
)

const (
	maxRooms     = 128
	maxGuests    = 8
	maxClients   = 512
	maxFrame     = 64 << 10
	roomLifetime = 2 * time.Hour
	joinTimeout  = 10 * time.Second
	setupTimeout = time.Minute
	writeTimeout = 5 * time.Second
)

type server struct {
	mu     sync.Mutex
	rooms  map[string]*room
	active int
	starts window
}

type room struct {
	invite  string
	expires time.Time
	host    *client
	guests  map[string]*client
}

type client struct {
	ctx    context.Context
	cancel context.CancelFunc
	conn   *websocket.Conn

	room *room
	id   string // 房主为空，其他成员由服务端生成；不能由客户端指定身份。
	// 以下状态由 server.mu 保护。禁止重新协商，避免把信令变成传输通道。
	offered  bool
	answered bool
}

// New 创建一个独立的内存房间服务，挂载到 /ws。生产环境由反代终止 TLS。
func New() http.Handler {
	return &server{rooms: make(map[string]*room)}
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 原生启动器不需要网页跨站访问；邀请码不得写到通常会被记录的 URL 中。
	if r.Method != http.MethodGet || r.Header.Get("Origin") != "" || r.URL.RawQuery != "" {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	if s.active >= maxClients || !s.starts.allow(time.Now(), time.Second, 64) {
		s.mu.Unlock()
		http.Error(w, "busy", http.StatusTooManyRequests)
		return
	}
	s.active++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}()

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxFrame)
	ctx, cancel := context.WithTimeout(context.Background(), roomLifetime)
	c := &client{ctx: ctx, cancel: cancel, conn: conn}
	defer cancel()

	first, ok := c.read(time.Now().Add(joinTimeout))
	if !ok {
		return
	}
	if code := s.register(c, first, time.Now()); code != "" {
		c.fail(code)
		return
	}
	defer s.leave(c)
	if c.id == "" {
		if !c.send(proto.Message{Type: "created", Invite: c.room.invite}) {
			return
		}
	} else {
		if !c.send(proto.Message{Type: "joined", Peer: c.id}) ||
			!c.room.host.send(proto.Message{Type: "peer_joined", Peer: c.id}) {
			return
		}
	}

	go c.keepAlive()
	// 访客不回答不能长期占满名额；普通心跳也不能刷新协商期限。
	deadline := c.room.expires
	if c.id != "" {
		deadline = minTime(deadline, time.Now().Add(setupTimeout))
	}
	var messages window
	for {
		m, ok := c.read(deadline)
		if !ok {
			return
		}
		if !messages.allow(time.Now(), time.Second, 16) {
			c.fail("rate_limited")
			return
		}
		if m == (proto.Message{Type: "ping"}) {
			if !c.send(proto.Message{Type: "pong"}) {
				return
			}
			continue
		}
		if !validSignal(m) {
			c.fail("invalid_message")
			return
		}
		target, code := s.route(c, m)
		if code == "peer_gone" {
			// 访客在房主收集 ICE 地址期间离开，迟到的 offer 不影响其他人。
			continue
		}
		if code != "" {
			c.fail(code)
			return
		}
		// 不持锁写网络；仅目标连接写超时，不断开房主的其他会话。
		if !target.send(m) && c.id != "" {
			return
		}
		deadline = c.room.expires
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// 10 个随机字节恰好编码为 16 个大写字符，不含 URL 敏感符号或填充。
func token() string {
	var b [10]byte
	rand.Read(b[:])
	return base32.StdEncoding.EncodeToString(b[:])
}

func (s *server) register(c *client, m proto.Message, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case m == (proto.Message{Type: "create"}):
		if len(s.rooms) >= maxRooms {
			return "busy"
		}
		invite := token()
		for s.rooms[invite] != nil {
			invite = token()
		}
		r := &room{invite: invite, expires: now.Add(roomLifetime), host: c, guests: make(map[string]*client)}
		s.rooms[invite] = r
		c.room = r
	case m == (proto.Message{Type: "join", Invite: m.Invite}):
		if len(m.Invite) != 16 {
			return "invalid_invite"
		}
		r := s.rooms[strings.ToUpper(m.Invite)]
		if r == nil || !now.Before(r.expires) || r.host.ctx.Err() != nil {
			return "invalid_invite"
		}
		if len(r.guests) >= maxGuests {
			return "room_full"
		}
		id := token()
		for r.guests[id] != nil {
			id = token()
		}
		c.room, c.id = r, id
		r.guests[id] = c
	default:
		return "invalid_message"
	}
	return ""
}

func (s *server) route(c *client, m proto.Message) (*client, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := c.room
	if s.rooms[r.invite] != r || !time.Now().Before(r.expires) {
		return nil, "expired"
	}
	if c == r.host && m.Type == "offer" {
		g := r.guests[m.Peer]
		if g == nil {
			return nil, "peer_gone"
		}
		if !g.offered {
			g.offered = true
			return g, ""
		}
	}
	if c.id != "" && m.Type == "answer" && c.id == m.Peer &&
		r.guests[c.id] == c && c.offered && !c.answered {
		c.answered = true
		return r.host, ""
	}
	return nil, "invalid_message"
}

func (s *server) leave(c *client) {
	c.cancel()
	r := c.room
	s.mu.Lock()
	if c == r.host {
		delete(s.rooms, r.invite)
		for _, guest := range r.guests {
			guest.cancel()
		}
		s.mu.Unlock()
		return
	}
	delete(r.guests, c.id)
	s.mu.Unlock()
	r.host.send(proto.Message{Type: "peer_left", Peer: c.id})
}

func (c *client) read(deadline time.Time) (proto.Message, bool) {
	ctx, cancel := context.WithDeadline(c.ctx, deadline)
	defer cancel()
	var m proto.Message
	typ, b, err := c.conn.Read(ctx)
	if err != nil {
		return m, false
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if typ != websocket.MessageText || !utf8.Valid(b) || d.Decode(&m) != nil || d.Decode(new(any)) != io.EOF {
		c.fail("invalid_message")
		return proto.Message{}, false
	}
	return m, true
}

func (c *client) send(m proto.Message) bool {
	b, err := json.Marshal(m)
	if err != nil || len(b) > maxFrame {
		return false
	}
	ctx, cancel := context.WithTimeout(c.ctx, writeTimeout)
	defer cancel()
	if c.conn.Write(ctx, websocket.MessageText, b) != nil {
		c.cancel()
		return false
	}
	return true
}

func (c *client) fail(code string) {
	c.send(proto.Message{Type: "error", Code: code})
}

func (c *client) keepAlive() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-t.C:
			ctx, cancel := context.WithTimeout(c.ctx, writeTimeout)
			err := c.conn.Ping(ctx)
			cancel()
			if err != nil {
				c.cancel()
				return
			}
		}
	}
}
