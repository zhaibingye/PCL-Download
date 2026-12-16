// Package peer 在房主和一位好友之间建立一条仅直连的 WebRTC 数据通道。
// 每个 Peer 只协商一次；建立连接后不再依赖信令连接或协商时的上下文。
package peer

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/logging"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

const (
	gatherLimit = 8 * time.Second
	maxSDP      = 32 << 10
)

var (
	errClosed = errors.New("直连已关闭")
	errSDP    = errors.New("需要有效的、仅含 UDP 直连候选的数据通道描述")
	errSetup  = errors.New("无法初始化直连")
)

type Peer struct {
	pc        *webrtc.PeerConnection
	loopback  bool
	ready     chan io.ReadWriteCloser
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// New 只允许 STUN，空字符串关闭 STUN。本机测试模式仅允许回环候选。
func New(stun string, includeLoopback bool) (*Peer, error) {
	cfg := webrtc.Configuration{}
	if stun != "" {
		if !strings.HasPrefix(stun, "stun:") || strings.ContainsAny(stun, "/?#@ \t\n\r") {
			return nil, errors.New("仅支持 stun:主机:端口，禁止中继")
		}
		cfg.ICEServers = []webrtc.ICEServer{{URLs: []string{stun}}}
	}
	var se webrtc.SettingEngine
	// Pion 的默认错误日志可能包含对端 IP 或完整候选，禁止写入启动器日志。
	se.LoggerFactory = &logging.DefaultLoggerFactory{Writer: io.Discard, DefaultLogLevel: logging.LogLevelDisabled}
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	if includeLoopback {
		cfg.ICEServers = nil
		se.SetNet(&loopbackNet{})
		se.SetIncludeLoopbackCandidate(true)
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	}
	se.SetIPFilter(func(ip net.IP) bool { return allowedIP(ip, includeLoopback) })
	se.SetSTUNGatherTimeout(4 * time.Second)
	se.SetSCTPMaxMessageSize(16 << 10)
	se.SetSCTPMaxReceiveBufferSize(1 << 20)
	se.DetachDataChannels()

	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(cfg)
	if err != nil {
		return nil, errSetup
	}
	p := &Peer{pc: pc, loopback: includeLoopback, ready: make(chan io.ReadWriteCloser, 1), done: make(chan struct{})}
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		if s == webrtc.PeerConnectionStateFailed || s == webrtc.PeerConnectionStateClosed {
			// 不在 Pion 的回调中同步等待传输栈停止。
			go p.Close()
		}
	})
	// 双方约定仅一个固定 ID 的可靠、有序通道；拒绝对端另开通道。
	pc.OnDataChannel(func(*webrtc.DataChannel) { go p.Close() })
	id, negotiated := uint16(0), true
	dc, err := pc.CreateDataChannel("pcl-v1", &webrtc.DataChannelInit{ID: &id, Negotiated: &negotiated})
	if err != nil {
		_ = p.Close()
		return nil, errSetup
	}
	dc.OnOpen(func() {
		stream, err := dc.DetachWithDeadline()
		if err != nil || p.Route() == "" {
			go p.Close()
			return
		}
		select {
		case <-p.done:
			_ = stream.Close()
		case p.ready <- stream:
		}
	})
	return p, nil
}

// Ready 仅在通道可用且选中可验证的直连路径时交付一次；失败请同时监听 Done。
func (p *Peer) Ready() <-chan io.ReadWriteCloser { return p.ready }
func (p *Peer) Done() <-chan struct{}            { return p.done }

func (p *Peer) Close() error {
	p.closeOnce.Do(func() {
		close(p.done)
		p.closeErr = p.pc.Close()
	})
	return p.closeErr
}

func (p *Peer) Offer(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	offer, err := p.pc.CreateOffer(nil)
	if err != nil {
		return "", errSetup
	}
	return p.gather(ctx, offer)
}

func (p *Peer) Answer(ctx context.Context, offer string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := p.setRemote(webrtc.SDPTypeOffer, offer); err != nil {
		return "", err
	}
	answer, err := p.pc.CreateAnswer(nil)
	if err != nil {
		return "", errSetup
	}
	return p.gather(ctx, answer)
}

func (p *Peer) SetAnswer(answer string) error {
	return p.setRemote(webrtc.SDPTypeAnswer, answer)
}

func (p *Peer) setRemote(kind webrtc.SDPType, raw string) error {
	if !validSDP(raw, p.loopback) {
		return errSDP
	}
	if err := p.pc.SetRemoteDescription(webrtc.SessionDescription{Type: kind, SDP: raw}); err != nil {
		return errSDP
	}
	return nil
}

// 一次交换完整 SDP，信令无须逐条转发候选。协商超时绝不退回中继。
func (p *Peer) gather(ctx context.Context, desc webrtc.SessionDescription) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gatherLimit)
	defer cancel()
	done := webrtc.GatheringCompletePromise(p.pc)
	if err := p.pc.SetLocalDescription(desc); err != nil {
		return "", errSetup
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-p.done:
		return "", errClosed
	case <-done:
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	result := p.pc.LocalDescription()
	if result == nil || !validSDP(result.SDP, p.loopback) {
		return "", errSDP
	}
	return result.SDP, nil
}

func allowedIP(ip net.IP, loopback bool) bool {
	if loopback {
		return ip.IsLoopback()
	}
	return ip.IsGlobalUnicast()
}

// 与 Pion 使用同一 SDP 和 ICE 解析器，避免仅检查字符串导致遗漏或误判。
func validSDP(raw string, loopback bool) bool {
	if len(raw) == 0 || len(raw) > maxSDP {
		return false
	}
	var parsed sdp.SessionDescription
	if parsed.Unmarshal([]byte(raw)) != nil || len(parsed.MediaDescriptions) != 1 {
		return false
	}
	md := parsed.MediaDescriptions[0]
	m := md.MediaName
	if m.Media != "application" || m.Port.Value == 0 || strings.Join(m.Protos, "/") != "UDP/DTLS/SCTP" ||
		len(m.Formats) != 1 || m.Formats[0] != "webrtc-datachannel" {
		return false
	}
	for _, a := range parsed.Attributes {
		if a.Key == "candidate" {
			return false
		}
	}
	n := 0
	for _, a := range md.Attributes {
		if a.Key != "candidate" {
			continue
		}
		n++
		if n > 128 {
			return false
		}
		c, err := ice.UnmarshalCandidate(a.Value)
		if err != nil || (c.Type() != ice.CandidateTypeHost && c.Type() != ice.CandidateTypeServerReflexive) ||
			(c.NetworkType() != ice.NetworkTypeUDP4 && c.NetworkType() != ice.NetworkTypeUDP6) ||
			c.Port() <= 0 || c.Port() > 65535 || !allowedIP(net.ParseIP(c.Address()), loopback) {
			return false
		}
	}
	return n > 0
}

// Route 读取实际选中的候选对，禁止泄露 IP 或端口。host/host 不一定意味着同一局域网。
func (p *Peer) Route() string {
	s := p.pc.SCTP()
	if s == nil || s.Transport() == nil || s.Transport().ICETransport() == nil {
		return ""
	}
	pair, err := s.Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil || !direct(pair.Local) || !direct(pair.Remote) {
		return ""
	}
	family := "IPv4"
	if net.ParseIP(pair.Remote.Address).To4() == nil {
		family = "IPv6"
	}
	return family + " UDP · " + pair.Local.Typ.String() + "/" + pair.Remote.Typ.String()
}

func direct(c *webrtc.ICECandidate) bool {
	return c != nil && c.Protocol == webrtc.ICEProtocolUDP && net.ParseIP(c.Address) != nil &&
		(c.Typ == webrtc.ICECandidateTypeHost || c.Typ == webrtc.ICECandidateTypeSrflx || c.Typ == webrtc.ICECandidateTypePrflx)
}
