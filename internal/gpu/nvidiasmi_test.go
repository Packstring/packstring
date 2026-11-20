package gpu

import "testing"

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
