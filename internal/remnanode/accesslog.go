package remnanode

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"regexp"
	"sync"
	"syscall"
	"time"
)

// Xray access log line:
// 2025/01/02 10:11:12.123456 from 1.2.3.4:51234 accepted tcp:example.com:443 [VLESS_IN >> DIRECT] email: alice
// Some versions print "from tcp:1.2.3.4:51234" or "[2001:db8::1]:51234".
var accessRe = regexp.MustCompile(`from (?:tcp:|udp:)?\[?([0-9a-fA-F.:]+?)\]?:\d+ accepted .*email: (\S+)`)

type ipSeen struct {
	user string
	ip   netip.Addr
}

// AccessLog tails the Xray access log and remembers user <-> IP pairs.
type AccessLog struct {
	path string
	ttl  time.Duration

	mu   sync.Mutex
	seen map[ipSeen]int64 // -> last seen unix
}

func NewAccessLog(path string, ttl time.Duration) *AccessLog {
	return &AccessLog{path: path, ttl: ttl, seen: map[ipSeen]int64{}}
}

// Pairs returns user -> ip -> last seen, evicting entries older than ttl.
func (a *AccessLog) Pairs(now time.Time) map[string]map[netip.Addr]int64 {
	cutoff := now.Add(-a.ttl).Unix()
	out := map[string]map[netip.Addr]int64{}
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, ts := range a.seen {
		if ts < cutoff {
			delete(a.seen, k)
			continue
		}
		if out[k.user] == nil {
			out[k.user] = map[netip.Addr]int64{}
		}
		out[k.user][k.ip] = ts
	}
	return out
}

func (a *AccessLog) handle(line string) {
	m := accessRe.FindStringSubmatch(line)
	if m == nil {
		return
	}
	ip, err := netip.ParseAddr(m[1])
	if err != nil {
		return
	}
	a.mu.Lock()
	a.seen[ipSeen{user: m[2], ip: ip.Unmap()}] = time.Now().Unix()
	a.mu.Unlock()
}

// Run follows the file like `tail -F`: starts at the end, survives rotation
// and truncation, and waits for the file to appear.
func (a *AccessLog) Run(ctx context.Context) {
	var (
		f      *os.File
		r      *bufio.Reader
		offset int64
		ino    uint64
	)
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	open := func(seekEnd bool) {
		nf, err := os.Open(a.path)
		if err != nil {
			return
		}
		st, _ := nf.Stat()
		if seekEnd {
			offset, _ = nf.Seek(0, io.SeekEnd)
		} else {
			offset = 0
		}
		f, r, ino = nf, bufio.NewReaderSize(nf, 64<<10), inode(st)
		slog.Info("tailing xray access log", "path", a.path)
	}
	open(true)

	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	var partial string
	for {
		if f != nil {
			for {
				line, err := r.ReadString('\n')
				offset += int64(len(line))
				if err != nil {
					partial += line
					break
				}
				a.handle(partial + line)
				partial = ""
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}

		st, err := os.Stat(a.path)
		switch {
		case err != nil:
			// file removed; keep reading old fd until a new one appears
		case f == nil:
			open(false)
		case inode(st) != ino || st.Size() < offset:
			// rotated or truncated
			f.Close()
			f = nil
			partial = ""
			open(false)
		}
	}
}

func inode(fi os.FileInfo) uint64 {
	if fi == nil {
		return 0
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino)
	}
	return 0
}
