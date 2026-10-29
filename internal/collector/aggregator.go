package collector

import (
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"statsservice/internal/config"
	"statsservice/internal/model"
	"statsservice/internal/netinfo"
	"statsservice/internal/remnanode"
	"statsservice/internal/sniffer"
)

// Aggregator gathers every metric into one Snapshot. Not safe for concurrent use.
type Aggregator struct {
	cfg      *config.Config
	hostname string
	cpu      *CPUCollector
	net      *NetCollector
	procs    *ProcessCollector
	sniffer  *sniffer.Sniffer   // nil when disabled
	remna    *remnanode.Manager // nil when disabled
}

func NewAggregator(cfg *config.Config, sn *sniffer.Sniffer, rm *remnanode.Manager) *Aggregator {
	host, _ := os.Hostname()
	if b, err := os.ReadFile(filepath.Join(cfg.HostRoot, "etc", "hostname")); err == nil {
		if h := strings.TrimSpace(string(b)); h != "" {
			host = h
		}
	}
	return &Aggregator{
		cfg:      cfg,
		hostname: host,
		cpu:      NewCPUCollector(cfg.ProcRoot),
		net:      NewNetCollector(cfg.ProcRoot, cfg.IfaceExclude),
		procs:    NewProcessCollector(cfg.ProcRoot, cfg.ProcessTop),
		sniffer:  sn,
		remna:    rm,
	}
}

func (a *Aggregator) Collect(now time.Time) *model.Snapshot {
	s := &model.Snapshot{
		NodeID:     a.cfg.NodeID,
		Hostname:   a.hostname,
		Timestamp:  now.UnixMilli(),
		IntervalMs: a.cfg.Interval.Milliseconds(),
		UptimeSec:  Uptime(a.cfg.ProcRoot),
	}
	fail := func(k string, err error) {
		if s.Errors == nil {
			s.Errors = map[string]string{}
		}
		s.Errors[k] = err.Error()
	}

	var err error
	if s.CPU, err = a.cpu.Collect(); err != nil {
		fail("cpu", err)
	}
	if s.Memory, err = CollectMemory(a.cfg.ProcRoot); err != nil {
		fail("memory", err)
	}
	disks, errs := CollectDisks(a.cfg.HostRoot, a.cfg.DiskPaths)
	s.Disks = disks
	for _, e := range errs {
		fail("disk", e)
	}
	if s.Network, err = a.net.Collect(now); err != nil {
		fail("network", err)
	}

	var cores int
	var memTotal uint64
	if s.CPU != nil {
		cores = s.CPU.Cores
	}
	if s.Memory != nil {
		memTotal = s.Memory.Total
	}
	if s.Processes, err = a.procs.Collect(now, cores, memTotal); err != nil {
		fail("processes", err)
	}

	var view remnanode.View
	if a.remna != nil {
		view = a.remna.View(now)
		s.Remnanode = view.Remnanode
		for i := range s.Processes {
			if n, ok := view.Names[s.Processes[i].Container]; ok {
				s.Processes[i].Container = n
			}
		}
	}

	s.Peers = a.peers(now, view)
	return s
}

// peers combines sniffer traffic, TCP connection counts and remnanode users.
func (a *Aggregator) peers(now time.Time, view remnanode.View) *model.Peers {
	var listen *netinfo.Listening
	var conns map[netip.Addr]int
	if a.cfg.ConnTrackingEnabled || a.sniffer != nil {
		listen = netinfo.ListenPorts(a.cfg.ProcRoot)
	}
	if a.sniffer != nil {
		a.sniffer.SetListening(listen)
	}
	if a.cfg.ConnTrackingEnabled {
		conns = netinfo.InboundConnections(a.cfg.ProcRoot, listen)
	}

	var traffic map[netip.Addr]sniffer.PeerStat
	out := &model.Peers{Source: "connections"}
	if a.sniffer != nil && a.sniffer.Active() {
		traffic = a.sniffer.Collect(now)
		out.Source = "sniffer"
		out.Dropped = a.sniffer.Dropped()
	}
	if traffic == nil && conns == nil {
		return nil
	}

	all := make(map[netip.Addr]*model.Peer, len(traffic)+len(conns))
	get := func(ip netip.Addr) *model.Peer {
		p := all[ip]
		if p == nil {
			p = &model.Peer{IP: ip.String()}
			all[ip] = p
		}
		return p
	}
	for ip, t := range traffic {
		p := get(ip)
		p.RxBytes, p.TxBytes = t.RxBytes, t.TxBytes
		p.RxBps, p.TxBps = round2(t.RxBps), round2(t.TxBps)
		p.RxPps, p.TxPps = round2(t.RxPps), round2(t.TxPps)
		p.FirstSeen, p.LastSeen = t.FirstSeen, t.LastSeen
	}
	for ip, n := range conns {
		if a.cfg.PeerExcludePrivate && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
			continue
		}
		get(ip).Connections = n
	}
	for ip, users := range view.IPUsers {
		if p, ok := all[ip]; ok {
			p.Users = users
		}
	}

	// fill per-IP traffic into each remnanode user's IP list
	if view.Remnanode != nil && view.Remnanode.Xray != nil {
		for i := range view.Remnanode.Xray.Users {
			ips := view.Remnanode.Xray.Users[i].IPs
			for j := range ips {
				ip, err := netip.ParseAddr(ips[j].IP)
				if err != nil {
					continue
				}
				if p, ok := all[ip]; ok {
					ips[j].RxBytes, ips[j].TxBytes = p.RxBytes, p.TxBytes
					ips[j].RxBps, ips[j].TxBps = p.RxBps, p.TxBps
				}
			}
		}
	}

	out.Count = len(all)
	out.List = make([]model.Peer, 0, len(all))
	for _, p := range all {
		out.List = append(out.List, *p)
	}
	sort.Slice(out.List, func(i, j int) bool {
		a, b := out.List[i], out.List[j]
		if sa, sb := a.RxBps+a.TxBps, b.RxBps+b.TxBps; sa != sb {
			return sa > sb
		}
		if ta, tb := a.RxBytes+a.TxBytes, b.RxBytes+b.TxBytes; ta != tb {
			return ta > tb
		}
		return a.Connections > b.Connections
	})
	if lim := a.cfg.PeersLimit; lim > 0 && len(out.List) > lim {
		out.List = out.List[:lim]
	}
	return out
}
