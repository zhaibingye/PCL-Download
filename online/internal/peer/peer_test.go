package peer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func testPeer(t *testing.T) *Peer {
	t.Helper()
	p, err := New("", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func TestRejectRelayAndNonUDP(t *testing.T) {
	for _, url := range []string{"turn:example.invalid:3478", "turns:example.invalid:5349", "stun:example.invalid:3478?transport=tcp"} {
		if p, err := New(url, false); err == nil {
			_ = p.Close()
			t.Fatal("不应接受中继或 TCP 配置")
		}
	}
	const base = "v=0\r\no=- 1 2 IN IP4 0.0.0.0\r\ns=-\r\nt=0 0\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n"
	const good = "a=candidate:1 1 udp 2130706431 192.168.1.3 5000 typ host\r\n"
	for _, candidate := range []string{
		good,
		"a=candidate:2 1 udp 1694498815 198.51.100.12 5100 typ srflx raddr 0.0.0.0 rport 9\r\n",
		"a=candidate:3 1 udp 1694498815 2001:db8::1 5200 typ srflx raddr :: rport 9\r\n",
	} {
		if !validSDP(base+candidate, false) || validSDP(base+candidate, true) {
			t.Fatal("常规直连候选应仅在非回环模式下可用")
		}
	}
	for _, bad := range []string{
		strings.Replace(good, "host", "relay raddr 192.168.1.1 rport 3478", 1),
		strings.Replace(good, "host", "prflx", 1),
		strings.Replace(good, "udp", "tcp", 1),
		strings.Replace(good, "192.168.1.3", "127.0.0.1", 1),
		strings.Replace(good, "192.168.1.3", "0.0.0.0", 1),
		strings.Replace(good, "192.168.1.3", "224.0.0.1", 1),
		"a=candidate:oops\r\n",
		"m=audio 9 UDP/TLS/RTP/SAVPF 111\r\n",
		strings.Repeat(good, 129),
	} {
		if validSDP(base+good+bad, false) {
			t.Fatal("不能因已有合法候选而放行另一个非法候选")
		}
	}
	if direct(&webrtc.ICECandidate{Typ: webrtc.ICECandidateTypeRelay, Address: "192.168.1.2", Protocol: webrtc.ICEProtocolUDP}) {
		t.Fatal("不允许使用已选中的中继地址")
	}
}

func TestCancelAndClose(t *testing.T) {
	p := testPeer(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Offer(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消协商: %v", err)
	}
	if err := p.SetAnswer("sensitive"); err != errSDP {
		t.Fatal("应拒绝无效描述，不返回原文")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Done():
	default:
		t.Fatal("关闭后未通知调用方")
	}
}

// 不配置外部 STUN，在同一台机器完成真实 ICE/DTLS/SCTP 握手和双向收发。
// 这项测试不证明跨 NAT 的成功率，也不运行游戏。
func TestDirectRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	host, guest := testPeer(t), testPeer(t)
	offer, err := host.Offer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := guest.Answer(ctx, offer)
	if err != nil {
		t.Fatal(err)
	}
	if err = host.SetAnswer(answer); err != nil {
		t.Fatal(err)
	}
	ready := func(p *Peer) io.ReadWriteCloser {
		t.Helper()
		select {
		case stream := <-p.Ready():
			route := p.Route()
			if route != "IPv4 UDP · host/host" && route != "IPv6 UDP · host/host" {
				t.Fatal("实际路径不是直接 UDP 候选对")
			}
			deadliner, ok := stream.(interface{ SetReadDeadline(time.Time) error })
			if !ok {
				t.Fatal("通道不支持读超时")
			}
			if err := deadliner.SetReadDeadline(time.Now().Add(4 * time.Second)); err != nil {
				t.Fatal(err)
			}
			return stream
		case <-p.Done():
			t.Fatal("建立通道时意外关闭")
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return nil
	}
	a, b := ready(host), ready(guest)
	cancel()
	for i := 0; i < 2; i++ {
		payload := bytes.Repeat([]byte{byte(200 + i)}, 16<<10)
		if n, err := a.Write(payload); err != nil || n != len(payload) {
			t.Fatalf("写入 %d 字节: %v", n, err)
		}
		got := make([]byte, len(payload))
		if _, err := io.ReadFull(b, got); err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("读回数据异常: %v", err)
		}
		a, b = b, a
	}
}
