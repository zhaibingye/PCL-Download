package signalserver

import (
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/zhaibingye/PCL-Download/online/internal/proto"
)

// 信令不是透明代理。只接受当前 Pion 单个数据通道会话使用的字段，
// 不允许音视频、附带任意数据、TCP、TURN 或后续 trickle 消息。
// 这里只约束信令格式与资源上限；各端还需独立校验 SDP、地址和实际选路。
var (
	originLine    = regexp.MustCompile(`^o=- [0-9]{1,20} [0-9]{1,20} IN IP4 0\.0\.0\.0$`)
	fieldLine     = regexp.MustCompile(`^a=(?:group:BUNDLE 0|mid:0|sendrecv|end-of-candidates|extmap-allow-mixed|msid-semantic:WMS\s?\*?|ice-options:trickle|sctp-port:5000|max-message-size:[0-9]{1,10}|sctp-init:[a-zA-Z0-9+/=]{1,768}|ice-(?:ufrag|pwd):[a-zA-Z0-9+/]{4,256}|setup:(?:actpass|active|passive)|fingerprint:sha-256 (?:[0-9A-Fa-f]{2}:){31}[0-9A-Fa-f]{2})$`)
	candidateLine = regexp.MustCompile(`^a=candidate:[0-9]{1,10} [12] (?i:udp) [0-9]{1,10} ([0-9A-Fa-f.:]+) ([0-9]{1,5}) typ (?:host|srflx)(?: raddr ([0-9A-Fa-f.:]+) rport ([0-9]{1,5}))?(?: ufrag [a-zA-Z0-9+/]{4,256})?(?: generation [0-9]{1,10})?$`)
)

func validSignal(m proto.Message) bool {
	if m != (proto.Message{Type: m.Type, Peer: m.Peer, SDP: m.SDP}) ||
		(m.Type != "offer" && m.Type != "answer") || len(m.Peer) != 16 || len(m.SDP) > 32<<10 {
		return false
	}
	if strings.Count(m.SDP, "\n") > 128 {
		return false
	}
	lines := strings.Split(strings.TrimSuffix(m.SDP, "\r\n"), "\r\n")
	if len(lines) < 5 || lines[0] != "v=0" || !originLine.MatchString(lines[1]) ||
		lines[2] != "s=-" || lines[3] != "t=0 0" {
		return false
	}
	seen := make(map[string]bool)
	candidates := 0
	for _, line := range lines[4:] {
		if len(line) > 1024 {
			return false
		}
		switch {
		case line == "m=application 9 UDP/DTLS/SCTP webrtc-datachannel":
			if seen["media"] {
				return false
			}
			seen["media"] = true
		case line == "c=IN IP4 0.0.0.0":
			if !seen["media"] || seen["connection"] {
				return false
			}
			seen["connection"] = true
		case strings.HasPrefix(line, "a=candidate:"):
			parts := candidateLine.FindStringSubmatch(line)
			if !seen["media"] || parts == nil || !validEndpoint(parts[1], parts[2], false) ||
				(parts[3] != "" && !validEndpoint(parts[3], parts[4], true)) {
				return false
			}
			candidates++
		case fieldLine.MatchString(line):
			key, _, _ := strings.Cut(line, ":")
			if seen[key] {
				return false
			}
			seen[key] = true
		default:
			return false
		}
	}
	return seen["media"] && seen["a=fingerprint"] && seen["a=ice-ufrag"] &&
		seen["a=ice-pwd"] && seen["a=sctp-port"] && seen["a=setup"] && candidates > 0
}

func validEndpoint(host, port string, related bool) bool {
	// Pion 默认隐藏 srflx 的关联内网地址，以 0.0.0.0:9 或 [::]:9 代替；
	// 仅可占位 raddr/rport，不能当作真正的候选地址。
	if related && port == "9" && (host == "0.0.0.0" || host == "::") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	p, err := strconv.ParseUint(port, 10, 16)
	return err == nil && p > 0
}
