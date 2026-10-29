// Package netinfo reads socket tables and routes from procfs.
package netinfo

import (
	"bufio"
	"encoding/hex"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// PortSet is a bitmap of 65536 ports.
type PortSet [1024]uint64

func (s *PortSet) Add(p uint16)      { s[p>>6] |= 1 << (p & 63) }
func (s *PortSet) Has(p uint16) bool { return s[p>>6]&(1<<(p&63)) != 0 }

// Listening holds local ports that accept inbound traffic.
type Listening struct {
	TCP PortSet
	UDP PortSet
}

const (
	tcpEstablished = "01"
	tcpListen      = "0A"
	udpUnconnected = "07"
)

type sockEntry struct {
	local, remote netip.AddrPort
	state         string
}

// ListenPorts returns TCP ports in LISTEN state and unconnected UDP ports.
func ListenPorts(procRoot string) *Listening {
	l := &Listening{}
	for _, f := range []string{"tcp", "tcp6"} {
		forEachSocket(filepath.Join(procRoot, "net", f), func(e sockEntry) {
			if e.state == tcpListen {
				l.TCP.Add(e.local.Port())
			}
		})
	}
	for _, f := range []string{"udp", "udp6"} {
		forEachSocket(filepath.Join(procRoot, "net", f), func(e sockEntry) {
			if e.state == udpUnconnected {
				l.UDP.Add(e.local.Port())
			}
		})
	}
	return l
}

// InboundConnections counts established TCP connections per remote IP whose
// local port is a listening port, i.e. clients connected to this server.
func InboundConnections(procRoot string, l *Listening) map[netip.Addr]int {
	out := make(map[netip.Addr]int)
	for _, f := range []string{"tcp", "tcp6"} {
		forEachSocket(filepath.Join(procRoot, "net", f), func(e sockEntry) {
			if e.state == tcpEstablished && l.TCP.Has(e.local.Port()) {
				out[e.remote.Addr()]++
			}
		})
	}
	return out
}

func forEachSocket(path string, fn func(sockEntry)) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Scan() // header
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 4 {
			continue
		}
		local, ok1 := parseHexAddr(fs[1])
		remote, ok2 := parseHexAddr(fs[2])
		if !ok1 || !ok2 {
			continue
		}
		fn(sockEntry{local: local, remote: remote, state: fs[3]})
	}
}

// parseHexAddr parses "0100007F:0050". Addresses are 32-bit words in host
// byte order (little-endian on amd64/arm64).
func parseHexAddr(s string) (netip.AddrPort, bool) {
	a, p, ok := strings.Cut(s, ":")
	if !ok {
		return netip.AddrPort{}, false
	}
	raw, err := hex.DecodeString(a)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.AddrPort{}, false
	}
	for i := 0; i < len(raw); i += 4 {
		raw[i], raw[i+1], raw[i+2], raw[i+3] = raw[i+3], raw[i+2], raw[i+1], raw[i]
	}
	port, err := strconv.ParseUint(p, 16, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	addr, _ := netip.AddrFromSlice(raw)
	return netip.AddrPortFrom(addr.Unmap(), uint16(port)), true
}

// DefaultRouteIfaces returns interfaces that carry a default route (IPv4 and IPv6).
func DefaultRouteIfaces(procRoot string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(n string) {
		if n != "" && n != "lo" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	if b, err := os.ReadFile(filepath.Join(procRoot, "net", "route")); err == nil {
		for _, line := range strings.Split(string(b), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) > 7 && f[1] == "00000000" && f[7] == "00000000" {
				add(f[0])
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(procRoot, "net", "ipv6_route")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) == 10 && f[0] == strings.Repeat("0", 32) && f[1] == "00" {
				add(f[9])
			}
		}
	}
	return out
}
