package netinfo

import (
	"os"
	"path/filepath"
	"testing"
)

const tcpTable = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:01BB 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1 1 0000000000000000 100 0 0 10 0
   1: 0100000A:01BB 0771CBCB:C350 01 00000000:00000000 00:00000000 00000000     0        0 2 1 0000000000000000 20 4 30 10 -1
   2: 0100000A:01BB 0771CBCB:C351 01 00000000:00000000 00:00000000 00000000     0        0 3 1 0000000000000000 20 4 30 10 -1
   3: 0100000A:D431 08080808:01BB 01 00000000:00000000 00:00000000 00000000     0        0 4 1 0000000000000000 20 4 30 10 -1
`

func TestInboundConnections(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "net"), 0o755)
	os.WriteFile(filepath.Join(root, "net", "tcp"), []byte(tcpTable), 0o644)

	l := ListenPorts(root)
	if !l.TCP.Has(443) || l.TCP.Has(54321) {
		t.Fatal("listen ports wrong")
	}
	conns := InboundConnections(root, l)
	if len(conns) != 1 {
		t.Fatalf("expected only the inbound client, got %v", conns)
	}
	for ip, n := range conns {
		if ip.String() != "203.203.113.7" || n != 2 {
			t.Fatalf("got %v=%d", ip, n)
		}
	}
}

func TestParseHexAddrV6Mapped(t *testing.T) {
	ap, ok := parseHexAddr("0000000000000000FFFF00000771CBCB:01BB")
	if !ok || ap.Addr().String() != "203.203.113.7" || ap.Port() != 443 {
		t.Fatalf("got %v %v", ap, ok)
	}
}
