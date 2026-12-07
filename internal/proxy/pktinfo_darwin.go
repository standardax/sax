package proxy

import (
	"net"
	"net/netip"
	"syscall"
)

// pktinfoOpt is the socket option giving each datagram's destination.
const pktinfoOpt = syscall.IP_RECVDSTADDR

// enablePktinfo asks for each UDP datagram's destination address (IP_RECVDSTADDR: macOS, where
// the tests run), best effort.
func enablePktinfo(c *net.UDPConn) {
	if rc, err := c.SyscallConn(); err == nil {
		rc.Control(func(fd uintptr) { _ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, pktinfoOpt, 1) })
	}
}

// pktDst is the destination address in a datagram's control messages, or the zero Addr.
func pktDst(oob []byte) netip.Addr {
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return netip.Addr{}
	}
	for _, m := range msgs {
		if m.Header.Level == syscall.IPPROTO_IP && m.Header.Type == syscall.IP_RECVDSTADDR && len(m.Data) >= 4 {
			return netip.AddrFrom4([4]byte(m.Data[:4]))
		}
	}
	return netip.Addr{}
}
