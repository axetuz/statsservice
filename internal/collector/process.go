package collector

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"statsservice/internal/model"
)

// Linux reports process times in USER_HZ, which is 100 on every mainstream arch.
const clkTck = 100

type procSample struct {
	ticks uint64
	start uint64 // starttime, guards against PID reuse
}

type ProcessCollector struct {
	procRoot string
	top      int
	pageSize uint64
	prev     map[int]procSample
	prevAt   time.Time
	// container id cache keyed by pid+starttime
	cgroups map[procSample]string
}

func NewProcessCollector(procRoot string, top int) *ProcessCollector {
	return &ProcessCollector{
		procRoot: procRoot,
		top:      top,
		pageSize: uint64(os.Getpagesize()),
		cgroups:  map[procSample]string{},
	}
}

// Collect returns the union of the top-N processes by CPU and the top-N by RSS.
func (c *ProcessCollector) Collect(now time.Time, cores int, memTotal uint64) ([]model.Process, error) {
	entries, err := os.ReadDir(c.procRoot)
	if err != nil {
		return nil, err
	}
	elapsed := now.Sub(c.prevAt).Seconds()
	cur := make(map[int]procSample, len(entries))
	procs := make([]model.Process, 0, len(entries))
	seenCg := make(map[procSample]string, len(c.cgroups))

	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(c.procRoot, e.Name(), "stat"))
		if err != nil {
			continue // process exited
		}
		p, s, ok := c.parseStat(pid, b)
		if !ok {
			continue
		}
		cur[pid] = s
		if prev, ok := c.prev[pid]; ok && prev.start == s.start && elapsed > 0 && s.ticks >= prev.ticks {
			p.CPU = round2(float64(s.ticks-prev.ticks) / clkTck / elapsed * 100)
			if cores > 0 {
				p.CPUTotal = round2(p.CPU / float64(cores))
			}
		}
		if memTotal > 0 {
			p.MemPercent = round2(float64(p.RSS) / float64(memTotal) * 100)
		}
		procs = append(procs, p)
	}
	c.prev, c.prevAt = cur, now

	selected := c.selectTop(procs)
	for i := range selected {
		p := &selected[i]
		key := cur[p.PID]
		id, ok := c.cgroups[key]
		if !ok {
			id = c.containerID(p.PID)
		}
		seenCg[key] = id
		p.Container = id
		p.Cmdline = c.cmdline(p.PID)
	}
	c.cgroups = seenCg
	return selected, nil
}

func (c *ProcessCollector) parseStat(pid int, b []byte) (model.Process, procSample, bool) {
	// comm may contain spaces and ')' so split on the last ')'.
	l, r := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if l < 0 || r < l {
		return model.Process{}, procSample{}, false
	}
	f := strings.Fields(string(b[r+1:]))
	// f[0] is field 3 (state); utime=14, stime=15, num_threads=20, starttime=22, rss=24
	if len(f) < 22 {
		return model.Process{}, procSample{}, false
	}
	u := func(field int) uint64 { v, _ := strconv.ParseUint(f[field-3], 10, 64); return v }
	return model.Process{
			PID:     pid,
			Name:    string(b[l+1 : r]),
			Threads: int(u(20)),
			RSS:     u(24) * c.pageSize,
		}, procSample{
			ticks: u(14) + u(15),
			start: u(22),
		}, true
}

func (c *ProcessCollector) selectTop(procs []model.Process) []model.Process {
	if c.top <= 0 || len(procs) <= c.top {
		sort.Slice(procs, func(i, j int) bool { return procs[i].CPU > procs[j].CPU })
		return procs
	}
	pick := make(map[int]bool, c.top*2)
	sort.Slice(procs, func(i, j int) bool { return procs[i].RSS > procs[j].RSS })
	for _, p := range procs[:c.top] {
		pick[p.PID] = true
	}
	sort.Slice(procs, func(i, j int) bool { return procs[i].CPU > procs[j].CPU })
	for _, p := range procs[:c.top] {
		pick[p.PID] = true
	}
	out := make([]model.Process, 0, len(pick))
	for _, p := range procs {
		if pick[p.PID] {
			out = append(out, p)
		}
	}
	return out
}

func (c *ProcessCollector) cmdline(pid int) string {
	b, err := os.ReadFile(filepath.Join(c.procRoot, strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(bytes.ReplaceAll(b, []byte{0}, []byte{' '})))
	if len(s) > 256 {
		s = s[:256]
	}
	return s
}

// containerID extracts a short docker/containerd id from /proc/<pid>/cgroup.
func (c *ProcessCollector) containerID(pid int) string {
	b, err := os.ReadFile(filepath.Join(c.procRoot, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		for _, part := range strings.Split(line, "/") {
			part = strings.TrimSuffix(part, ".scope")
			if i := strings.LastIndexAny(part, "-:"); i >= 0 {
				part = part[i+1:]
			}
			if len(part) == 64 && isHex(part) {
				return part[:12]
			}
		}
	}
	return ""
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
			return false
		}
	}
	return true
}
