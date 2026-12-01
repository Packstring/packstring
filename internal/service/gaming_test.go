package service

import "testing"

func TestGamingStateRoundTripKeepsRestoreOrderAndUniqueIDs(t *testing.T) {
	b, err := EncodeGamingState(GamingState{Enabled: true, Models: []string{"gpu-a", "gpu-b", "gpu-a", ""}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeGamingState(b)
	if err != nil || !got.Enabled || len(got.Models) != 2 || got.Models[0] != "gpu-a" || got.Models[1] != "gpu-b" {
		t.Fatalf("state=%+v err=%v", got, err)
	}
}
