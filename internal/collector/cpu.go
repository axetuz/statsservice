package collector

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"statsservice/internal/model"
)

// cpuTimes holds jiffies from one /proc/stat "cpu" line.
type cpuTimes struct {
	user, nice, system, idle, iowait, irq, softirq, steal uint64
}

func (t cpuTimes) total() uint64 {
	// guest/guest_nice are already included in user/nice.
	return t.user + t.nice + t.system + t.idle + t.iowait + t.irq + t.softirq + t.steal
}

type CPUCollector struct {
	procRoot string
	prev     cpuTimes
	prevCore []cpuTimes
}

func NewCPUCollector(procRoot string) *CPUCollector {
	return &CPUCollector{procRoot: procRoot}
}

func (c *CPUCollector) Collect() (*model.CPU, error) {
	all, cores, err := readProcStat(filepath.Join(c.procRoot, "stat"))
	if err != nil {
		return nil, err
	}

	out := &model.CPU{Cores: len(cores), PerCore: make([]float64, len(cores))}
	if c.prev.total() > 0 {
		d := delta(c.prev, all)
		if dt := float64(d.total()); dt > 0 {
			pct := func(v uint64) float64 { return round2(float64(v) / dt * 100) }
			out.User, out.Nice, out.System = pct(d.user), pct(d.nice), pct(d.system)
			out.Idle, out.IOWait = pct(d.idle), pct(d.iowait)
			out.IRQ, out.SoftIRQ, out.Steal = pct(d.irq), pct(d.softirq), pct(d.steal)
			out.Usage = round2(100 - out.Idle - out.IOWait)
		}
		if len(c.prevCore) == len(cores) {
			for i := range cores {
				d := delta(c.prevCore[i], cores[i])
				if dt := float64(d.total()); dt > 0 {
					out.PerCore[i] = round2(100 * (1 - float64(d.idle+d.iowait)/dt))
				}
			}
		}
	}
	c.prev, c.prevCore = all, cores

	if b, err := os.ReadFile(filepath.Join(c.procRoot, "loadavg")); err == nil {
		f := strings.Fields(string(b))
		if len(f) >= 3 {
			out.Load1, _ = strconv.ParseFloat(f[0], 64)
			out.Load5, _ = strconv.ParseFloat(f[1], 64)
			out.Load15, _ = strconv.ParseFloat(f[2], 64)
		}
	}
	return out, nil
}

func readProcStat(path string) (all cpuTimes, cores []cpuTimes, err error) {
	f, err := os.Open(path)
	if err != nil {
		return all, nil, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "cpu") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 9 {
			continue
		}
		var v [8]uint64
		for i := range v {
			v[i], _ = strconv.ParseUint(fields[i+1], 10, 64)
		}
		t := cpuTimes{v[0], v[1], v[2], v[3], v[4], v[5], v[6], v[7]}
		if fields[0] == "cpu" {
			all = t
		} else {
			cores = append(cores, t)
		}
	}
	if all.total() == 0 {
		return all, nil, fmt.Errorf("no cpu line in %s", path)
	}
	return all, cores, sc.Err()
}

func delta(a, b cpuTimes) cpuTimes {
	sub := func(x, y uint64) uint64 {
		if y < x {
			return 0
		}
		return y - x
	}
	return cpuTimes{
		sub(a.user, b.user), sub(a.nice, b.nice), sub(a.system, b.system), sub(a.idle, b.idle),
		sub(a.iowait, b.iowait), sub(a.irq, b.irq), sub(a.softirq, b.softirq), sub(a.steal, b.steal),
	}
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

// Uptime returns host uptime in seconds.
func Uptime(procRoot string) float64 {
	b, err := os.ReadFile(filepath.Join(procRoot, "uptime"))
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}
