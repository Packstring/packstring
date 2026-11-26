package gpu

import (
	"strconv"
	"strings"
)

func parseCounterLUID(name string) (string, bool) {
	name = strings.ToLower(name)
	i := strings.Index(name, "luid_")
	if i < 0 {
		return "", false
	}
	name = name[i:]
	if j := strings.Index(name, "_phys_"); j > 0 {
		name = name[:j]
	}
	if !strings.HasPrefix(name, "luid_") || !strings.Contains(name, "_0x") {
		return "", false
	}
	return name, true
}

func parseProcessCounterName(name string) (pid int, luid string, ok bool) {
	name = strings.ToLower(name)
	rest, ok := strings.CutPrefix(name, "pid_")
	if !ok {
		return 0, "", false
	}
	pidText, luid, ok := strings.Cut(rest, "_")
	if !ok {
		return 0, "", false
	}
	pid, err := strconv.Atoi(pidText)
	if err != nil {
		return 0, "", false
	}
	if i := strings.Index(luid, "_phys_"); i > 0 {
		luid = luid[:i]
	}
	return pid, luid, true
}
