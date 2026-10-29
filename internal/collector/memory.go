package collector

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"statsservice/internal/model"
)

func CollectMemory(procRoot string) (*model.Memory, error) {
	f, err := os.Open(filepath.Join(procRoot, "meminfo"))
	if err != nil {
		return nil, err
	}
	defer f.Close()

	kv := make(map[string]uint64, 16)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		key, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		v, _ := strconv.ParseUint(fields[0], 10, 64)
		kv[key] = v * 1024 // values are in kB
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	m := &model.Memory{
		Total:     kv["MemTotal"],
		Free:      kv["MemFree"],
		Available: kv["MemAvailable"],
		Buffers:   kv["Buffers"],
		Cached:    kv["Cached"] + kv["SReclaimable"],
		SwapTotal: kv["SwapTotal"],
		SwapUsed:  kv["SwapTotal"] - kv["SwapFree"],
	}
	if m.Available == 0 { // kernels < 3.14
		m.Available = m.Free + m.Buffers + m.Cached
	}
	if m.Total > m.Available {
		m.Used = m.Total - m.Available
	}
	if m.Total > 0 {
		m.UsedPercent = round2(float64(m.Used) / float64(m.Total) * 100)
	}
	return m, nil
}
