package peer

import (
	"net"

	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
)

// loopbackNet 仅用于用户明确指定的本机测试。只公布回环地址，不枚举
// 实机网卡，不向外部 STUN 发包；收发仍然使用系统的真实 UDP 套接字。
type loopbackNet struct{ stdnet.Net }

func (*loopbackNet) Interfaces() ([]*transport.Interface, error) {
	iface := transport.NewInterface(net.Interface{
		Index: 1, Name: "lo", MTU: 1500, Flags: net.FlagUp | net.FlagLoopback,
	})
	iface.AddAddress(&net.IPNet{IP: net.IPv4(127, 0, 0, 1), Mask: net.CIDRMask(8, 32)})
	return []*transport.Interface{iface}, nil
}
