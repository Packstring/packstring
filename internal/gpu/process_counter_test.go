package gpu

import "testing"

func TestParseProcessCounterName(t *testing.T) {
	tests := []struct {
		name string
		pid  int
		luid string
		ok   bool
	}{
		{"pid_47664_luid_0x00000000_0x0001A4A6_phys_0", 47664, "luid_0x00000000_0x0001a4a6", true},
		{"PID_7_LUID_0x1", 7, "luid_0x1", true},
		{"pid_nope_luid_0x1_phys_0", 0, "", false},
		{"gpu_7_luid_0x1_phys_0", 0, "", false},
	}
	for _, tt := range tests {
		pid, luid, ok := parseProcessCounterName(tt.name)
		if pid != tt.pid || luid != tt.luid || ok != tt.ok {
			t.Errorf("parseProcessCounterName(%q) = (%d, %q, %v), want (%d, %q, %v)", tt.name, pid, luid, ok, tt.pid, tt.luid, tt.ok)
		}
	}
}

func TestParseCounterLUID(t *testing.T) {
	for _, tt := range []struct {
		name string
		want string
		ok   bool
	}{
		{"engtype_3D_luid_0x00000000_0x0001A4A6_phys_0_eng_7", "luid_0x00000000_0x0001a4a6", true},
		{"pid_4_luid_0x1_phys_0", "luid_0x1", true},
		{"engtype_3D_phys_0", "", false},
	} {
		got, ok := parseCounterLUID(tt.name)
		if got != tt.want || ok != tt.ok {
			t.Errorf("parseCounterLUID(%q) = (%q, %v), want (%q, %v)", tt.name, got, ok, tt.want, tt.ok)
		}
	}
}
