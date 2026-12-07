//go:build linux

package proxy

import (
	"net"
	"net/netip"
	"syscall"
)

// pktinfoOpt is the socket option giving each datagram's destination.
const pktinfoOpt = syscall.IP_PKTINFO

// enablePktinfo asks for each UDP datagram's destination address (IP_PKTINFO), best effort.
func enablePktinfo(c *net.UDPConn) {
	if rc, err := c.SyscallConn(); err == nil {
		rc.Control(func(fd uintptr) { _ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, pktinfoOpt, 1) })
	}
}

// pktDst is the destination address in a datagram's control messages (struct in_pktinfo:
// ifindex, spec_dst, addr), or the zero Addr.
func pktDst(oob []byte) netip.Addr {
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return netip.Addr{}
	}
	for _, m := range msgs {
		if m.Header.Level == syscall.IPPROTO_IP && m.Header.Type == syscall.IP_PKTINFO && len(m.Data) >= 12 {
			return pktinfoDst(m.Data)
		}
	}
	return netip.Addr{}
}
