// Package remnanode talks to the Remnawave node container: Docker API for the
// container itself, Xray gRPC API and access log for users and their IPs.
package remnanode

import (
	"context"
	"log/slog"
	"math"
	"net/netip"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"statsservice/internal/model"
)

type Options struct {
	Container     string
	DockerSocket  string
	XrayAPIAddr   string
	AccessLogPath string
	PollInterval  time.Duration
	IPTTL         time.Duration
}

type userCounters struct{ up, down int64 }

type userState struct {
	prevUp, prevDown   int64 // raw xray counters at last poll
	totalUp, totalDown uint64
	upBps, downBps     float64
	ips                map[netip.Addr]int64 // from xray online list
}

type Manager struct {
	opts   Options
	docker *Docker
	xray   *XrayClient
	alog   *AccessLog

	mu            sync.RWMutex
	container     *model.Container
	xrayOK        bool
	sys           *model.XraySys
	users         map[string]*userState
	online        map[string]bool
	names         map[string]string // short container id -> name
	errors        []string
	lastPoll      time.Time
	prevCPU       [2]uint64 // container total, system
	onlineListAPI bool
}

func New(opts Options) *Manager {
	m := &Manager{opts: opts, users: map[string]*userState{}, onlineListAPI: true}
	if _, err := os.Stat(opts.DockerSocket); err == nil {
		m.docker = NewDocker(opts.DockerSocket)
	} else {
		slog.Warn("docker socket not available, container stats disabled", "path", opts.DockerSocket)
	}
	if opts.XrayAPIAddr != "" {
		x, err := NewXrayClient(opts.XrayAPIAddr)
		if err != nil {
			slog.Warn("xray api client", "err", err)
		} else {
			m.xray = x
		}
	}
	if opts.AccessLogPath != "" {
		m.alog = NewAccessLog(opts.AccessLogPath, opts.IPTTL)
	}
	return m
}

func (m *Manager) Docker() *Docker { return m.docker }

func (m *Manager) Run(ctx context.Context) {
	if m.alog != nil {
		go m.alog.Run(ctx)
	}
	if m.xray != nil {
		defer m.xray.Close()
	}
	t := time.NewTicker(m.opts.PollInterval)
	defer t.Stop()
	for {
		m.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *Manager) poll(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, m.opts.PollInterval)
	defer cancel()
	var errs []string

	if m.docker != nil {
		if err := m.pollDocker(ctx); err != nil {
			errs = append(errs, "docker: "+err.Error())
		}
	}
	if m.xray != nil {
		if err := m.pollXray(ctx); err != nil {
			errs = append(errs, "xray: "+err.Error())
			m.mu.Lock()
			m.xrayOK = false
			m.mu.Unlock()
		}
	}
	m.mu.Lock()
	m.errors = errs
	m.mu.Unlock()
}

func (m *Manager) pollDocker(ctx context.Context) error {
	if names, err := m.docker.ContainerNames(ctx); err == nil {
		m.mu.Lock()
		m.names = names
		m.mu.Unlock()
	}
	ci, err := m.docker.Inspect(ctx, m.opts.Container)
	if err != nil {
		m.mu.Lock()
		m.container = nil
		m.mu.Unlock()
		return err
	}
	c := &model.Container{
		Name:         strings.TrimPrefix(ci.Name, "/"),
		ID:           shortID(ci.ID),
		Image:        ci.Config.Image,
		State:        ci.State.Status,
		StartedAt:    ci.State.StartedAt,
		RestartCount: ci.RestartCount,
	}
	if ci.State.Health != nil {
		c.Health = ci.State.Health.Status
	}
	if ci.State.Status == "running" {
		if st, err := m.docker.Stats(ctx, m.opts.Container); err == nil {
			cur := [2]uint64{st.CPUStats.CPUUsage.TotalUsage, st.CPUStats.SystemUsage}
			m.mu.RLock()
			prev := m.prevCPU
			m.mu.RUnlock()
			if prev[1] > 0 && cur[1] > prev[1] && cur[0] >= prev[0] {
				cpus := max(st.CPUStats.OnlineCPUs, 1)
				c.CPU = round2(float64(cur[0]-prev[0]) / float64(cur[1]-prev[1]) * float64(cpus) * 100)
			}
			m.mu.Lock()
			m.prevCPU = cur
			m.mu.Unlock()

			c.MemUsage, c.MemLimit = st.MemoryStats.Usage, st.MemoryStats.Limit
			// same as `docker stats`: exclude page cache
			if v, ok := st.MemoryStats.Stats["inactive_file"]; ok && v < c.MemUsage {
				c.MemUsage -= v
			} else if v, ok := st.MemoryStats.Stats["total_inactive_file"]; ok && v < c.MemUsage {
				c.MemUsage -= v
			}
		}
	}
	m.mu.Lock()
	m.container = c
	m.mu.Unlock()
	return nil
}

func (m *Manager) pollXray(ctx context.Context) error {
	now := time.Now()
	stats, err := m.xray.QueryStats(ctx, "user>>>", false)
	if err != nil {
		return err
	}
	if s, err := m.xray.GetSysStats(ctx); err == nil {
		m.mu.Lock()
		m.sys = &model.XraySys{Uptime: s.Uptime, NumGoroutine: s.NumGoroutine, Alloc: s.Alloc, Sys: s.Sys}
		m.mu.Unlock()
	}

	// "user>>>alice>>>traffic>>>uplink" -> alice
	raw := map[string]userCounters{}
	for name, v := range stats {
		parts := strings.Split(name, ">>>")
		if len(parts) != 4 || parts[0] != "user" || parts[2] != "traffic" {
			continue
		}
		u := raw[parts[1]]
		switch parts[3] {
		case "uplink":
			u.up = v
		case "downlink":
			u.down = v
		}
		raw[parts[1]] = u
	}

	online, err := m.onlineUsers(ctx, raw)
	if err != nil {
		return err
	}
	ips := m.onlineIPs(ctx, online)

	m.mu.Lock()
	defer m.mu.Unlock()
	elapsed := now.Sub(m.lastPoll).Seconds()
	for name, v := range raw {
		u := m.users[name]
		if u == nil {
			u = &userState{prevUp: v.up, prevDown: v.down}
			m.users[name] = u
			continue
		}
		// Remnawave panel polls these counters with reset=true, so a drop
		// means "reset happened", not negative traffic.
		dUp, dDown := counterDelta(u.prevUp, v.up), counterDelta(u.prevDown, v.down)
		u.totalUp += dUp
		u.totalDown += dDown
		if elapsed > 0 {
			u.upBps, u.downBps = round2(float64(dUp)/elapsed), round2(float64(dDown)/elapsed)
		}
		u.prevUp, u.prevDown = v.up, v.down
	}
	for name, u := range m.users {
		if _, ok := raw[name]; !ok {
			delete(m.users, name) // user removed from xray config
			continue
		}
		u.ips = ips[name]
	}
	m.online = make(map[string]bool, len(online))
	for _, n := range online {
		m.online[n] = true
	}
	m.xrayOK = true
	m.lastPoll = now
	return nil
}

func counterDelta(prev, cur int64) uint64 {
	if cur < prev {
		return uint64(cur)
	}
	return uint64(cur - prev)
}

// onlineUsers uses GetAllOnlineUsers when available; otherwise treats users
// with non-zero traffic as candidates for the IP list query.
func (m *Manager) onlineUsers(ctx context.Context, raw map[string]userCounters) ([]string, error) {
	if m.onlineListAPI {
		names, err := m.xray.GetAllOnlineUsers(ctx)
		if err == nil {
			out := make([]string, 0, len(names))
			for _, n := range names {
				// "user>>>alice>>>online"
				if p := strings.Split(n, ">>>"); len(p) == 3 {
					out = append(out, p[1])
				} else {
					out = append(out, n)
				}
			}
			return out, nil
		}
		if status.Code(err) != codes.Unimplemented {
			return nil, err
		}
		slog.Info("xray has no GetAllOnlineUsers, falling back to per-user queries")
		m.onlineListAPI = false
	}
	var out []string
	m.mu.RLock()
	for name, v := range raw {
		if u := m.users[name]; u != nil && (v.up != u.prevUp || v.down != u.prevDown) {
			out = append(out, name)
		}
	}
	m.mu.RUnlock()
	return out, nil
}

func (m *Manager) onlineIPs(ctx context.Context, users []string) map[string]map[netip.Addr]int64 {
	out := make(map[string]map[netip.Addr]int64, len(users))
	var mu sync.Mutex
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for _, name := range users {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			list, err := m.xray.GetStatsOnlineIpList(ctx, "user>>>"+name+">>>online")
			if err != nil || len(list) == 0 {
				return
			}
			ips := make(map[netip.Addr]int64, len(list))
			for s, ts := range list {
				if a, err := netip.ParseAddr(s); err == nil {
					ips[a.Unmap()] = ts
				}
			}
			mu.Lock()
			out[name] = ips
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// View is a consistent copy of remnanode state for one snapshot.
type View struct {
	Remnanode *model.Remnanode
	IPUsers   map[netip.Addr][]string
	Names     map[string]string
}

// View returns users with traffic or online status, and the IP -> users map
// used to label sniffer peers.
func (m *Manager) View(now time.Time) View {
	var alog map[string]map[netip.Addr]int64
	if m.alog != nil {
		alog = m.alog.Pairs(now)
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	r := &model.Remnanode{Container: m.container, Errors: m.errors}
	ipUsers := map[netip.Addr][]string{}
	addIP := func(ip netip.Addr, user string) {
		for _, u := range ipUsers[ip] {
			if u == user {
				return
			}
		}
		ipUsers[ip] = append(ipUsers[ip], user)
	}

	x := &model.Xray{APIAvailable: m.xrayOK, Sys: m.sys}
	names := make(map[string]bool, len(m.users)+len(alog))
	for n := range m.users {
		names[n] = true
	}
	for n := range alog {
		names[n] = true
	}
	for name := range names {
		us := model.UserStat{User: name, Online: m.online[name]}
		if u := m.users[name]; u != nil {
			us.Uplink, us.Downlink = u.totalUp, u.totalDown
			us.UplinkBps, us.DownlinkBps = u.upBps, u.downBps
			for ip, ts := range u.ips {
				us.IPs = append(us.IPs, model.UserIP{IP: ip.String(), LastSeen: ts, Source: "xray"})
				addIP(ip, name)
			}
		}
		for ip, ts := range alog[name] {
			if u := m.users[name]; u != nil {
				if _, dup := u.ips[ip]; dup {
					continue
				}
			}
			us.IPs = append(us.IPs, model.UserIP{IP: ip.String(), LastSeen: ts, Source: "accesslog"})
			addIP(ip, name)
		}
		if len(us.IPs) > 0 {
			us.Online = true
		}
		if !us.Online && us.Uplink+us.Downlink == 0 {
			continue // idle user, skip to keep payload small
		}
		if us.Online {
			x.OnlineUsers++
		}
		x.Users = append(x.Users, us)
	}
	sort.Slice(x.Users, func(i, j int) bool {
		a, b := x.Users[i], x.Users[j]
		if sa, sb := a.UplinkBps+a.DownlinkBps, b.UplinkBps+b.DownlinkBps; sa != sb {
			return sa > sb
		}
		return a.User < b.User
	})
	if m.xray != nil || m.alog != nil {
		r.Xray = x
	}
	return View{Remnanode: r, IPUsers: ipUsers, Names: m.names}
}

// Restart restarts the remnanode container.
func (m *Manager) Restart(ctx context.Context) error {
	if m.docker == nil {
		return os.ErrNotExist
	}
	return m.docker.Restart(ctx, m.opts.Container)
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
