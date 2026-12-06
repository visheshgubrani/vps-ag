package daemon

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// memoryBytes reads MemTotal from /proc/meminfo.
func memoryBytes() uint64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "MemTotal:"); ok {
			kb, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
			if err == nil {
				return kb * 1024
			}
		}
	}
	return 0
}

// diskBytes returns the total and free bytes of the filesystem holding path.
func diskBytes(path string) (total, free uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0
	}
	bs := uint64(st.Bsize) //nolint:gosec // block size is never negative
	return st.Blocks * bs, st.Bavail * bs
}
