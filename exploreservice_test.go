package main

import (
	"testing"

	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/hf"
)

func TestJudgeAndRecommend(t *testing.T) {
	gpus := []gpu.GPU{{Index: 0, TotalMiB: 16048}, {Index: 1, TotalMiB: 24560}}
	free := map[int]int{0: 5600, 1: 20000}
	pool := (16048 - headroomMiB) + (24560 - headroomMiB)

	if _, o := judge(4000, gpus, free, pool); o != FitNow {
		t.Errorf("4 GiB: %s", o)
	}
	if fits, o := judge(19000, gpus, free, pool); o != FitNow || fits[0].Status != FitTooBig {
		t.Errorf("19 GiB: %s %+v", o, fits)
	}
	if _, o := judge(23000, gpus, free, pool); o != FitWhenFree {
		t.Errorf("23 GiB: %s", o)
	}
	if _, o := judge(30000, gpus, free, pool); o != FitSplit {
		t.Errorf("30 GiB: %s", o)
	}
	if _, o := judge(60000, gpus, free, pool); o != FitTooBig {
		t.Errorf("60 GiB: %s", o)
	}

	qs := []hf.Quant{{ID: "q2"}, {ID: "q4"}, {ID: "q8"}, {ID: "bf16"}}
	fits := map[string]QuantFit{
		"q2":   {Done: true, Overall: FitNow},
		"q4":   {Done: true, Overall: FitNow},
		"q8":   {Done: true, Overall: FitWhenFree},
		"bf16": {Done: true, Overall: FitTooBig},
	}
	if r := recommend(qs, fits); r != "q4" {
		t.Errorf("recommend = %s, want the biggest that fits now", r)
	}
	fits["q2"], fits["q4"] = QuantFit{Done: true, Overall: FitWhenFree}, QuantFit{Done: true, Overall: FitWhenFree}
	if r := recommend(qs, fits); r != "q8" {
		t.Errorf("recommend = %s, want the biggest that fits when free", r)
	}
}
