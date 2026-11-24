package gpu

import (
	"strconv"
	"strings"
)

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
