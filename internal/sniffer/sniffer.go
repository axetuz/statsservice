// Package sniffer counts traffic per remote IP using AF_PACKET sockets.
package sniffer

import (
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"statsservice/internal/netinfo"
)

type counter struct {
	rxBytes, txBytes uint64
	rxPkts, txPkts   uint64
	firstSeen        int64
	lastSeen         int64
}

type shard struct {
	mu sync.Mutex
	m  map[netip.Addr]*counter
}

// PeerStat is the cumulative traffic and current rate for one remote IP.
type PeerStat struct {
	RxBytes, TxBytes uint64
	RxBps, TxBps     float64
	RxPps, TxPps     float64
	FirstSeen        int64
	LastSeen         int64
}

type Options struct {
	Ifaces         []string
	Workers        int
	TTL            time.Duration
	ExcludePrivate bool
	// InboundOnly counts only packets to/from local listening ports, so
	// outbound connections made by the node (e.g. Xray to websites) are ignored.
	InboundOnly bool
}

type Sniffer struct {
	opts    Options
	listen  atomic.Pointer[netinfo.Listening]
	dropped atomic.Uint64
	active  atomic.Bool

	shardsMu sync.Mutex
	shards   []*shard

	prev   map[netip.Addr]counter
	prevAt time.Time
}

func New(opts Options) *Sniffer {
	s := &Sniffer{opts: opts}
	s.listen.Store(&netinfo.Listening{})
	return s
}

// SetListening updates the set of local listening ports used by InboundOnly.
func (s *Sniffer) SetListening(l *netinfo.Listening) { s.listen.Store(l) }

// Active reports whether capture sockets are open.
func (s *Sniffer) Active() bool { return s.active.Load() }

// Dropped returns packets dropped by the kernel because we were too slow.
func (s *Sniffer) Dropped() uint64 { return s.dropped.Load() }

func (s *Sniffer) newShard() *shard {
	sh := &shard{m: make(map[netip.Addr]*counter, 1024)}
	s.shardsMu.Lock()
	s.shards = append(s.shards, sh)
	s.shardsMu.Unlock()
	return sh
}

func (s *Sniffer) keep(a netip.Addr) bool {
	if !a.IsValid() || a.IsLoopback() || a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	if s.opts.ExcludePrivate && (a.IsPrivate() || a.IsLinkLocalUnicast()) {
		return false
	}
	return true
}

// account records one packet. outgoing=true means node -> peer.
func (sh *shard) account(peer netip.Addr, size uint64, outgoing bool, now int64) {
	sh.mu.Lock()
	c := sh.m[peer]
	if c == nil {
		c = &counter{firstSeen: now}
		sh.m[peer] = c
	}
	if outgoing {
		c.txBytes += size
		c.txPkts++
	} else {
		c.rxBytes += size
		c.rxPkts++
	}
	c.lastSeen = now
	sh.mu.Unlock()
}

// Collect merges all shards, evicts idle peers and computes per-second rates.
func (s *Sniffer) Collect(now time.Time) map[netip.Addr]PeerStat {
	cutoff := now.Add(-s.opts.TTL).Unix()
	merged := make(map[netip.Addr]counter, len(s.prev))

	s.shardsMu.Lock()
	shards := s.shards
	s.shardsMu.Unlock()
	for _, sh := range shards {
		sh.mu.Lock()
		for ip, c := range sh.m {
			if c.lastSeen < cutoff {
				delete(sh.m, ip)
				continue
			}
			m := merged[ip]
			m.rxBytes += c.rxBytes
			m.txBytes += c.txBytes
			m.rxPkts += c.rxPkts
			m.txPkts += c.txPkts
			if m.firstSeen == 0 || c.firstSeen < m.firstSeen {
				m.firstSeen = c.firstSeen
			}
			m.lastSeen = max(m.lastSeen, c.lastSeen)
			merged[ip] = m
		}
		sh.mu.Unlock()
	}

	elapsed := now.Sub(s.prevAt).Seconds()
	out := make(map[netip.Addr]PeerStat, len(merged))
	for ip, c := range merged {
		st := PeerStat{
			RxBytes: c.rxBytes, TxBytes: c.txBytes,
			FirstSeen: c.firstSeen, LastSeen: c.lastSeen,
		}
		if p, ok := s.prev[ip]; ok && elapsed > 0 {
			st.RxBps = perSec(p.rxBytes, c.rxBytes, elapsed)
			st.TxBps = perSec(p.txBytes, c.txBytes, elapsed)
			st.RxPps = perSec(p.rxPkts, c.rxPkts, elapsed)
			st.TxPps = perSec(p.txPkts, c.txPkts, elapsed)
		} else if elapsed > 0 && !s.prevAt.IsZero() {
			// new peer: everything it sent happened during this interval
			st.RxBps = float64(c.rxBytes) / elapsed
			st.TxBps = float64(c.txBytes) / elapsed
			st.RxPps = float64(c.rxPkts) / elapsed
			st.TxPps = float64(c.txPkts) / elapsed
		}
		out[ip] = st
	}
	s.prev, s.prevAt = merged, now
	return out
}

func perSec(prev, cur uint64, sec float64) float64 {
	if cur < prev {
		return 0
	}
	return float64(cur-prev) / sec
}
