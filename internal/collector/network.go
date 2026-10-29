package collector

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"statsservice/internal/model"
)

type NetCollector struct {
	procRoot string
	exclude  *regexp.Regexp
	prev     map[string]model.IfaceStats
	prevAt   time.Time
}

func NewNetCollector(procRoot string, exclude *regexp.Regexp) *NetCollector {
	return &NetCollector{procRoot: procRoot, exclude: exclude}
}

func (c *NetCollector) Collect(now time.Time) (*model.Network, error) {
	cur, err := readNetDev(filepath.Join(c.procRoot, "net", "dev"))
	if err != nil {
		return nil, err
	}
	elapsed := now.Sub(c.prevAt).Seconds()

	out := &model.Network{Total: model.IfaceStats{Name: "total"}}
	for name, s := range cur {
		if c.exclude != nil && c.exclude.MatchString(name) {
			continue
		}
		if p, ok := c.prev[name]; ok && elapsed > 0 {
			s.RxBps = rate(p.RxBytes, s.RxBytes, elapsed)
			s.TxBps = rate(p.TxBytes, s.TxBytes, elapsed)
			s.RxPps = rate(p.RxPackets, s.RxPackets, elapsed)
			s.TxPps = rate(p.TxPackets, s.TxPackets, elapsed)
		}
		t := &out.Total
		t.RxBytes += s.RxBytes
		t.TxBytes += s.TxBytes
		t.RxPackets += s.RxPackets
		t.TxPackets += s.TxPackets
		t.RxErrors += s.RxErrors
		t.TxErrors += s.TxErrors
		t.RxDropped += s.RxDropped
		t.TxDropped += s.TxDropped
		t.RxBps += s.RxBps
		t.TxBps += s.TxBps
		t.RxPps += s.RxPps
		t.TxPps += s.TxPps
		out.Interfaces = append(out.Interfaces, s)
	}
	sort.Slice(out.Interfaces, func(i, j int) bool { return out.Interfaces[i].Name < out.Interfaces[j].Name })

	c.prev, c.prevAt = cur, now
	return out, nil
}

func readNetDev(path string) (map[string]model.IfaceStats, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := make(map[string]model.IfaceStats)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue // header lines
		}
		fs := strings.Fields(rest)
		if len(fs) < 16 {
			continue
		}
		u := func(i int) uint64 { v, _ := strconv.ParseUint(fs[i], 10, 64); return v }
		name = strings.TrimSpace(name)
		out[name] = model.IfaceStats{
			Name:    name,
			RxBytes: u(0), RxPackets: u(1), RxErrors: u(2), RxDropped: u(3),
			TxBytes: u(8), TxPackets: u(9), TxErrors: u(10), TxDropped: u(11),
		}
	}
	return out, sc.Err()
}

func rate(prev, cur uint64, seconds float64) float64 {
	if cur < prev { // counter reset / wrap
		return 0
	}
	return round2(float64(cur-prev) / seconds)
}
