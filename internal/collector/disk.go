package collector

import (
	"path/filepath"

	"golang.org/x/sys/unix"

	"statsservice/internal/model"
)

// CollectDisks reports usage for each path. Paths are host paths; they are
// resolved under hostRoot (the host "/" bind-mounted into the container).
func CollectDisks(hostRoot string, paths []string) ([]model.Disk, []error) {
	var (
		out  []model.Disk
		errs []error
	)
	for _, p := range paths {
		var st unix.Statfs_t
		if err := unix.Statfs(filepath.Join(hostRoot, p), &st); err != nil {
			errs = append(errs, err)
			continue
		}
		bsize := uint64(st.Bsize)
		total := st.Blocks * bsize
		free := st.Bavail * bsize // available to unprivileged users, like df
		used := (st.Blocks - st.Bfree) * bsize
		d := model.Disk{
			Path:        p,
			Total:       total,
			Used:        used,
			Free:        free,
			InodesTotal: st.Files,
			InodesFree:  st.Ffree,
		}
		if used+free > 0 {
			d.UsedPercent = round2(float64(used) / float64(used+free) * 100)
		}
		out = append(out, d)
	}
	return out, errs
}
