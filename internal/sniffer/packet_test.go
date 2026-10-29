package sniffer

import (
	"net/netip"
	"testing"
)

func TestParseIPv4(t *testing.T) {
	pkt := make([]byte, 40)
	pkt[0] = 0x45 // v4, ihl=5
	pkt[9] = protoTCP
	copy(pkt[12:16], []byte{203, 0, 113, 7}) // src (client)
	copy(pkt[16:20], []byte{10, 0, 0, 1})    // dst (node)
	pkt[20], pkt[21] = 0xc3, 0x50            // src port 50000
	pkt[22], pkt[23] = 0x01, 0xbb            // dst port 443

	peer, port, l4, ok := parse(pkt, ethPIPv4, false)
	if !ok || peer != netip.MustParseAddr("203.0.113.7") || port != 443 || l4 != protoTCP {
		t.Fatalf("incoming: got %v %d %d %v", peer, port, l4, ok)
	}

	// same header seen as outgoing: peer is dst, local port is src
	peer, port, _, _ = parse(pkt, ethPIPv4, true)
	if peer != netip.MustParseAddr("10.0.0.1") || port != 50000 {
		t.Fatalf("outgoing: got %v %d", peer, port)
	}
}

func TestParseIPv6(t *testing.T) {
	pkt := make([]byte, 48)
	pkt[0] = 0x60
	pkt[6] = protoUDP
	src := netip.MustParseAddr("2001:db8::5").As16()
	copy(pkt[8:24], src[:])
	pkt[42], pkt[43] = 0x01, 0xbb

	peer, port, l4, ok := parse(pkt, ethPIPv6, false)
	if !ok || peer.String() != "2001:db8::5" || port != 443 || l4 != protoUDP {
		t.Fatalf("got %v %d %d %v", peer, port, l4, ok)
	}
}
