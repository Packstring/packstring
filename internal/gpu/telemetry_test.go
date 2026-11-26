package gpu

import (
	"testing"
	"time"
)

// sensorsFrom builds a sensor array from index=value pairs, as dumped from
// ADL2_New_QueryPMLogData_Get (only supported sensors are listed).
func sensorsFrom(values map[int]int32) adlSensorArray {
	var s adlSensorArray
	for i, v := range values {
		s[i] = adlSensor{supported: true, value: v}
	}
	return s
}

func TestParseADLSensors7900XTXUnderLoad(t *testing.T) {
	// Real RX 7900 XTX during generation (2026-11-25), all supported sensors.
	got := parseADLSensors(sensorsFrom(map[int]int32{
		1: 2767, 2: 2487, 8: 47, 9: 54, 14: 0, 15: 0, 19: 80, 20: 19, 21: 1018, 27: 65,
		38: 0, 39: 0, 40: 3, 41: 16, 46: 0, 47: 0, 48: 0, 49: 0, 52: 77, 53: 0, 54: 0, 55: 0, 56: 0, 57: 0, 73: 241,
	}))
	want := adlReadings{tempC: 47, hotspotC: 65, powerW: 241, gpuClockMHz: 2767, memoryClockMHz: 2487, utilPct: 80,
		tempAvailable: true, hotspotAvailable: true, powerAvailable: true, clocksAvailable: true, utilAvailable: true}
	if got != want {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestParseADLSensorsAPU(t *testing.T) {
	// Real Ryzen iGPU (AMD Radeon(TM) Graphics), idle: no edge temperature or
	// board power. The GFX temperature stands in; ASIC power (23) is the whole
	// package, so power stays unavailable.
	got := parseADLSensors(sensorsFrom(map[int]int32{
		1: 600, 2: 2400, 3: 1200, 7: 100, 16: 1015, 17: 9, 18: 9, 19: 0, 21: 1355, 23: 58,
		28: 44, 29: 45, 30: 35, 31: 26, 35: 0, 40: 3, 41: 16,
	}))
	if got.tempC != 44 || got.hotspotAvailable || got.powerAvailable || got.gpuClockMHz != 600 || !got.utilAvailable || got.utilPct != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestParseADLSensorsNothingSupported(t *testing.T) {
	got := parseADLSensors(adlSensorArray{})
	if got != (adlReadings{}) {
		t.Fatalf("got %+v, want nothing available", got)
	}
}

func TestHistoryStoreBoundsAndThrottleHint(t *testing.T) {
	h := NewHistoryStore()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	add := func(clock, temp int) Sample {
		return h.Add([]Sample{{Index: 4, LUID: "luid_1", GPUClockMHz: clock, TempC: temp, UtilPct: 90, UtilAvailable: true}})[0]
	}
	add(2000, 80)
	now = now.Add(time.Minute)
	add(2000, 90)
	now = now.Add(time.Minute)
	if got := add(1500, 90); !got.Throttling || len(got.History) != 3 {
		t.Fatalf("throttle/history = throttling %v, %d points", got.Throttling, len(got.History))
	}
	now = now.Add(2 * time.Second) // a second page polling: no extra point
	if got := add(1500, 90); len(got.History) != 3 {
		t.Fatalf("history length after a 2 s poll = %d, want 3", len(got.History))
	}
	now = now.Add(11 * time.Minute)
	got := add(1500, 90)
	if len(got.History) != 1 {
		t.Fatalf("history length after expiry = %d, want 1", len(got.History))
	}
}

func TestIsThrottlingNeedsLoadAndThermalPeak(t *testing.T) {
	points := []TelemetryPoint{
		{TempC: 85, GPUClockMHz: 2000, UtilPct: 90, UtilAvailable: true},
		{TempC: 90, GPUClockMHz: 2000, UtilPct: 90, UtilAvailable: true},
		{TempC: 90, GPUClockMHz: 1500, UtilPct: 90, UtilAvailable: true},
	}
	if !IsThrottling(points) {
		t.Fatal("expected a thermal clock-drop hint")
	}
	points[2].UtilPct = 20
	if IsThrottling(points) {
		t.Fatal("idle clock drop should not be reported as throttling")
	}
	points[2].UtilPct = 90
	points[2].TempC = 70
	if IsThrottling(points) {
		t.Fatal("cool clock drop should not be reported as throttling")
	}
}
