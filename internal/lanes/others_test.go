package lanes

import (
	"testing"

	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/procs"
)

// The situation that prompted this: LM Studio had Qwen 27B split over both
// cards while llama-swap had nothing loaded, and the lanes looked empty.
func TestOthers(t *testing.T) {
	all := map[int]procs.Proc{
		23072: {PID: 23072, Parent: 1, Exe: "LM Studio.exe"},
		47664: {PID: 47664, Parent: 23072, Exe: "llama-server.exe"},
		500:   {PID: 500, Parent: 1, Exe: "llama-swap.exe"},
		501:   {PID: 501, Parent: 500, Exe: "llama-server.exe"},
		2540:  {PID: 2540, Parent: 1, Exe: "dwm.exe"},
		3764:  {PID: 3764, Parent: 1, Exe: "dwm.exe"},
		20372: {PID: 20372, Parent: 1, Exe: "chrome.exe"},
		9000:  {PID: 9000, Parent: 1, Exe: "llama-server.exe"},
	}
	usage := []gpu.ProcessUsage{
		{PID: 47664, UsedMiB: 14830},
		{PID: 501, UsedMiB: 9000}, // llama-swap's own model: not "other"
		{PID: 2540, UsedMiB: 632},
		{PID: 3764, UsedMiB: 760},
		{PID: 20372, UsedMiB: 413},
		{PID: 9000, UsedMiB: 3000},
		{PID: 77, UsedMiB: 50}, // exited between the two reads
	}
	cmdlines := map[int]string{
		47664: `C:\lms\llama-server.exe --model C:\Users\x\.lmstudio\models\Qwen3.8-27B-Q4_K_M.gguf --api-key secret`,
		9000:  `llama-server -m "D:\my models\small.gguf"`,
	}
	got := Others(usage, all, 500, func(pid int) string { return cmdlines[pid] })
	if len(got) != 3 {
		t.Fatalf("got %d entries: %+v", len(got), got)
	}
	if g := got[0]; g.App != "LM Studio" || g.Model != "Qwen3.8-27B-Q4_K_M.gguf" || g.UsedMiB != 14830 {
		t.Errorf("LM Studio entry = %+v", g)
	}
	if g := got[1]; g.App != "llama-server" || g.Model != "small.gguf" {
		t.Errorf("plain llama-server entry = %+v", g)
	}
	if g := got[2]; g.App != "Desktop and other apps" || g.UsedMiB != 632+760+413+50 || g.Detail != "dwm, chrome, exited process" {
		t.Errorf("desktop entry = %+v", g)
	}
}

func TestIsDescendant(t *testing.T) {
	all := map[int]procs.Proc{1: {PID: 1}, 2: {PID: 2, Parent: 1}, 3: {PID: 3, Parent: 2}, 4: {PID: 4, Parent: 4}}
	if !procs.IsDescendant(all, 3, 1) || procs.IsDescendant(all, 1, 3) || procs.IsDescendant(all, 4, 1) || procs.IsDescendant(all, 3, 0) {
		t.Error("IsDescendant wrong")
	}
}
