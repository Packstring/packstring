package gpu

import (
	"os"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as an nvidia-smi that hangs (FAKE_SMI_HANG=1).
func TestMain(m *testing.M) {
	if os.Getenv("FAKE_SMI_HANG") == "1" {
		time.Sleep(time.Hour)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// A hung nvidia-smi (bad driver state) must not stall sampling forever.
func TestNvidiaSMITimesOut(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SMI_HANG", "1")
	start := time.Now()
	_, err = NvidiaSMI{Path: self, Timeout: 300 * time.Millisecond}.Sample()
	if err == nil || !strings.Contains(err.Error(), "didn't answer") {
		t.Errorf("err = %v, want a timeout", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s to give up", d)
	}
}

func TestParseList(t *testing.T) {
	rows, err := parseCSV("0, NVIDIA GeForce RTX 4090, GPU-aaa, 24564\n1, NVIDIA GeForce RTX 3090, GPU-bbb, 24576\n")
	if err != nil {
		t.Fatal(err)
	}
	gpus, err := parseList(rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(gpus) != 2 || gpus[1].Name != "NVIDIA GeForce RTX 3090" || gpus[0].TotalMiB != 24564 {
		t.Errorf("got %+v", gpus)
	}
}

func TestParseSampleNA(t *testing.T) {
	rows, err := parseCSV("0, 1200, 23000, 5, 41, [N/A]\n")
	if err != nil {
		t.Fatal(err)
	}
	s, err := parseSample(rows)
	if err != nil {
		t.Fatal(err)
	}
	if s[0].UsedMiB != 1200 || s[0].FreeMiB != 23000 || s[0].PowerW != 0 {
		t.Errorf("got %+v", s[0])
	}
}
