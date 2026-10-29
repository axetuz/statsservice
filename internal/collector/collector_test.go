package collector

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func write(t *testing.T, root, name, data string) {
	t.Helper()
	p := filepath.Join(root, name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCPUSteal(t *testing.T) {
	root := t.TempDir()
	c := NewCPUCollector(root)
	write(t, root, "stat", "cpu  100 0 100 700 0 0 0 100 0 0\ncpu0 100 0 100 700 0 0 0 100 0 0\n")
	c.Collect()
	// +100 user, +100 idle, +200 steal over 400 jiffies
	write(t, root, "stat", "cpu  200 0 100 800 0 0 0 300 0 0\ncpu0 200 0 100 800 0 0 0 300 0 0\n")
	got, err := c.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if got.Steal != 50 || got.User != 25 || got.Usage != 75 || got.PerCore[0] != 75 {
		t.Fatalf("got %+v", got)
	}
}

func TestProcessCPU(t *testing.T) {
	root := t.TempDir()
	stat := func(ticks string) string {
		// pid (comm) state ppid ... utime(14) stime(15) ... threads(20) ... starttime(22) vsize rss(24)
		return "42 (xray (main)) S 1 1 1 0 -1 0 0 0 0 0 " + ticks + " 0 0 0 20 0 8 0 555 1000 256 0\n"
	}
	write(t, root, "42/stat", stat("100"))
	pc := NewProcessCollector(root, 10)
	t0 := time.Unix(1000, 0)
	pc.Collect(t0, 4, 1<<30)
	write(t, root, "42/stat", stat("150")) // +50 ticks = 0.5s CPU in 1s
	ps, err := pc.Collect(t0.Add(time.Second), 4, 1<<30)
	if err != nil || len(ps) != 1 {
		t.Fatal(ps, err)
	}
	p := ps[0]
	if p.Name != "xray (main)" || p.CPU != 50 || p.CPUTotal != 12.5 || p.Threads != 8 || p.RSS != 256*uint64(os.Getpagesize()) {
		t.Fatalf("got %+v", p)
	}
}

func TestMemory(t *testing.T) {
	root := t.TempDir()
	write(t, root, "meminfo", "MemTotal: 1000 kB\nMemFree: 200 kB\nMemAvailable: 400 kB\nSwapTotal: 100 kB\nSwapFree: 40 kB\n")
	m, err := CollectMemory(root)
	if err != nil || m.Used != 600*1024 || m.UsedPercent != 60 || m.SwapUsed != 60*1024 {
		t.Fatalf("got %+v %v", m, err)
	}
}
