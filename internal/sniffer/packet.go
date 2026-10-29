package sniffer

import "net/netip"

const (
	ethPIPv4 = 0x0800
	ethPIPv6 = 0x86DD
	protoTCP = 6
	protoUDP = 17
)

// parse returns the remote address and the local port of the packet.
func parse(b []byte, ethProto uint16, outgoing bool) (peer netip.Addr, localPort uint16, l4 uint8, ok bool) {
	var src, dst netip.Addr
	var l4off int
	switch ethProto {
	case ethPIPv4:
		if len(b) < 20 || b[0]>>4 != 4 {
			return
		}
		ihl := int(b[0]&0x0f) * 4
		l4 = b[9]
		src = netip.AddrFrom4([4]byte(b[12:16]))
		dst = netip.AddrFrom4([4]byte(b[16:20]))
		if fragOff := uint16(b[6]&0x1f)<<8 | uint16(b[7]); fragOff == 0 {
			l4off = ihl
		}
	case ethPIPv6:
		if len(b) < 40 || b[0]>>4 != 6 {
			return
		}
		l4 = b[6]
		src = netip.AddrFrom16([16]byte(b[8:24])).Unmap()
		dst = netip.AddrFrom16([16]byte(b[24:40])).Unmap()
		l4off = 40
	default:
		return
	}

	if outgoing {
		peer = dst
	} else {
		peer = src
	}
	if (l4 == protoTCP || l4 == protoUDP) && l4off > 0 && len(b) >= l4off+4 {
		srcPort := uint16(b[l4off])<<8 | uint16(b[l4off+1])
		dstPort := uint16(b[l4off+2])<<8 | uint16(b[l4off+3])
		if outgoing {
			localPort = srcPort
		} else {
			localPort = dstPort
		}
	}
	return peer, localPort, l4, true
}
