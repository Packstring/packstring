package langateway

import "testing"

func TestFormatSchedulerEvent(t *testing.T) {
	tests := []struct {
		name  string
		event SchedulerEvent
		want  string
	}{
		{
			name:  "switch without unloading",
			event: SchedulerEvent{Kind: "switch", Model: "new-model"},
			want:  "LAN scheduler switched to new-model",
		},
		{
			name:  "switch with unloading",
			event: SchedulerEvent{Kind: "switch", Model: "new-model", Unloading: []string{"gpu-a", "gpu-b"}},
			want:  "LAN scheduler switched to new-model, unloading gpu-a, gpu-b",
		},
		{
			name:  "hold",
			event: SchedulerEvent{Kind: "hold", Model: "new-model", WaitingFor: "running-model"},
			want:  "LAN scheduler holding new-model while running-model is in flight",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := FormatSchedulerEvent(test.event); got != test.want {
				t.Fatalf("FormatSchedulerEvent() = %q, want %q", got, test.want)
			}
		})
	}
}
