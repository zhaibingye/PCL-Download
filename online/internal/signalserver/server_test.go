package signalserver

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/zhaibingye/PCL-Download/online/internal/proto"
)

const peerID = "ABCDEFGHIJKLMNOP"

var sample = "v=0\r\no=- 1 2 IN IP4 0.0.0.0\r\ns=-\r\nt=0 0\r\n" +
	"a=fingerprint:sha-256 " + strings.Repeat("A1:", 31) + "A1\r\n" +
	"a=group:BUNDLE 0\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n" +
	"c=IN IP4 0.0.0.0\r\na=setup:actpass\r\na=mid:0\r\na=sendrecv\r\n" +
	"a=sctp-port:5000\r\na=max-message-size:16384\r\na=ice-ufrag:ABCD\r\n" +
	"a=ice-pwd:abcdefghijklmnopqrstuvwxyz\r\n" +
	"a=candidate:123 1 udp 42 2001:db8::1 50001 typ host ufrag ABCD generation 0\r\n" +
	"a=candidate:456 2 udp 98 192.0.2.1 55000 typ srflx raddr 192.168.1.1 rport 50001\r\n" +
	"a=end-of-candidates\r\n"

func TestSignalOnly(t *testing.T) {
	m := proto.Message{Type: "offer", Peer: peerID, SDP: sample}
	if !validSignal(m) {
		t.Fatal("合法的 UDP 候选被拒绝")
	}
	for _, addr := range []string{"0.0.0.0", "::"} {
		m.SDP = strings.Replace(sample, "192.168.1.1 rport 50001", addr+" rport 9", 1)
		if !validSignal(m) {
			t.Fatal("拒绝了 Pion 默认隐藏的关联地址")
		}
	}
	for _, changed := range []string{
		strings.Replace(sample, "192.0.2.1 55000", "0.0.0.0 9", 1),
		strings.Replace(sample, "typ host", "typ relay", 1),
		strings.Replace(sample, "typ srflx", "typ relay", 1),
		strings.Replace(sample, "udp", "tcp", 1),
		strings.Replace(sample, "50001", "70000", 1),
		sample + "a=private:secret\r\n",
		sample + "m=audio 9 RTP/AVP 0\r\n",
		sample + strings.Repeat("a=mid:0\r\n", 128),
		strings.Repeat("a", 32<<10+1),
	} {
		m.SDP = changed
		if validSignal(m) {
			t.Fatal("接收了非约定的信令")
		}
	}
	m.SDP, m.Message = sample, "payload"
	if validSignal(m) {
		t.Fatal("接受了附带载荷")
	}
}

func TestRegistrationLimitsAndExpiry(t *testing.T) {
	s := New().(*server)
	host := &client{ctx: context.Background()}
	now := time.Now()
	if s.register(host, proto.Message{Type: "create"}, now) != "" || len(host.room.invite) != 16 {
		t.Fatal("建房失败")
	}
	join := proto.Message{Type: "join", Invite: host.room.invite}
	if got := s.register(&client{}, join, now.Add(roomLifetime)); got != "invalid_invite" {
		t.Fatal("未拒绝过期邀请码")
	}
	for range maxGuests {
		if got := s.register(&client{}, join, now); got != "" {
			t.Fatal("未达到人数限制时拒绝入房")
		}
	}
	if got := s.register(&client{}, join, now); got != "room_full" {
		t.Fatal("未限制房间人数")
	}
}

func TestRoutingIsolation(t *testing.T) {
	s := New().(*server)
	h1, h2 := &client{ctx: context.Background()}, &client{ctx: context.Background()}
	now := time.Now()
	s.register(h1, proto.Message{Type: "create"}, now)
	s.register(h2, proto.Message{Type: "create"}, now)
	a, b := &client{}, &client{}
	for _, guest := range []*client{a, b} {
		s.register(guest, proto.Message{Type: "join", Invite: h1.room.invite}, now)
	}
	offer := proto.Message{Type: "offer", Peer: a.id}
	answer := proto.Message{Type: "answer", Peer: a.id}
	expect := func(sender *client, msg proto.Message, want *client) {
		t.Helper()
		if got, code := s.route(sender, msg); got != want || (code == "") != (want != nil) {
			t.Fatalf("信令路由错误，返回码 %q", code)
		}
	}
	expect(h2, offer, nil)
	expect(a, answer, nil)
	expect(b, offer, nil)
	expect(h1, offer, a)
	expect(h1, offer, nil)
	expect(b, answer, nil)
	expect(a, answer, h1)
	expect(a, answer, nil)
}

// 真实 WebSocket 的本机测试：多个访客之间隔离，失败只清理自己的席位。
func TestRoomWebSocket(t *testing.T) {
	srv := httptest.NewServer(New())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dial := func() *websocket.Conn {
		t.Helper()
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.CloseNow() })
		return c
	}
	send := func(c *websocket.Conn, msg proto.Message) {
		t.Helper()
		if err := wsjson.Write(ctx, c, msg); err != nil {
			t.Fatal(err)
		}
	}
	recv := func(c *websocket.Conn, typ string) proto.Message {
		t.Helper()
		var m proto.Message
		if err := wsjson.Read(ctx, c, &m); err != nil {
			t.Fatal(err)
		}
		if m.Type != typ {
			t.Fatalf("期待 %q，收到 %q，返回码 %q", typ, m.Type, m.Code)
		}
		return m
	}
	h := dial()
	send(h, proto.Message{Type: "create"})
	code := recv(h, "created").Invite
	join := func() (*websocket.Conn, string) {
		t.Helper()
		c := dial()
		send(c, proto.Message{Type: "join", Invite: code})
		id := recv(c, "joined").Peer
		if id == "" || recv(h, "peer_joined").Peer != id {
			t.Fatal("入房事件中的身份不一致")
		}
		return c, id
	}
	a, idA := join()
	b, idB := join()
	send(h, proto.Message{Type: "offer", Peer: idA, SDP: sample})
	if m := recv(a, "offer"); m.Peer != idA || m.SDP != sample {
		t.Fatal("转发了错误的 offer")
	}
	send(b, proto.Message{Type: "answer", Peer: idA, SDP: sample})
	recv(b, "error")
	if recv(h, "peer_left").Peer != idB {
		t.Fatal("错误断开了其他玩家")
	}
	send(h, proto.Message{Type: "offer", Peer: idB, SDP: sample})
	send(a, proto.Message{Type: "answer", Peer: idA, SDP: sample})
	if recv(h, "answer").Peer != idA {
		t.Fatal("其他玩家掉线影响了现有连接")
	}
	send(h, proto.Message{Type: "ping"})
	recv(h, "pong")
	_ = h.CloseNow()
	if _, _, err := a.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("房主信令断开后未及时清理房间")
	}
	late := dial()
	send(late, proto.Message{Type: "join", Invite: code})
	if recv(late, "error").Code != "invalid_invite" {
		t.Fatal("接收了已关闭的房间")
	}
}
