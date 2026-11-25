package gpu

// ADL_PMLOG_SENSORS indexes from the ADL SDK's adl_defines.h
// (GPUOpen-LibrariesAndSDKs/display-library, include/adl_defines.h). They are
// kept next to the pure parser so sensor-array handling is testable on any
// OS. Checked on an RX 7900 XTX on 2026-11-25: under load GFXCLK ~2750,
// MEMCLK 2487, EDGE 50, HOTSPOT 69, ACTIVITY_GFX 80, BOARD_POWER ~243; idle
// EDGE 39, BOARD_POWER 8. Values are already in MHz, degrees C, percent and
// watts (no milli-units).
const (
	adlPMLogClkGFX      = 1   // ADL_PMLOG_CLK_GFXCLK (MHz)
	adlPMLogClkMem      = 2   // ADL_PMLOG_CLK_MEMCLK (MHz)
	adlPMLogTempEdge    = 8   // ADL_PMLOG_TEMPERATURE_EDGE (C)
	adlPMLogActivityGFX = 19  // ADL_PMLOG_INFO_ACTIVITY_GFX (%)
	adlPMLogTempHotspot = 27  // ADL_PMLOG_TEMPERATURE_HOTSPOT (C)
	adlPMLogTempGFX     = 28  // ADL_PMLOG_TEMPERATURE_GFX (C); APUs have no edge sensor
	adlPMLogBoardPower  = 73  // ADL_PMLOG_BOARD_POWER (W); what Adrenalin shows as board power
	adlPMLogMaxSensors  = 256 // ADL_PMLOG_MAX_SENSORS
)

type adlSensor struct {
	supported bool
	value     int32
}

type adlSensorArray [adlPMLogMaxSensors]adlSensor

type adlReadings struct {
	tempC, hotspotC  int
	powerW           float64
	gpuClockMHz      int
	memoryClockMHz   int
	utilPct          int
	tempAvailable    bool
	hotspotAvailable bool
	powerAvailable   bool
	clocksAvailable  bool
	utilAvailable    bool
}

// parseADLSensors reads ADL2_New_QueryPMLogData_Get's sensor array. It is
// independent of the DLL and adapter lookup. (ADLPMLogDataOutput.size is the
// struct's size in bytes, 2052, not a sensor count, so it isn't used here.)
func parseADLSensors(sensors adlSensorArray) adlReadings {
	get := func(index int) (int32, bool) {
		if index < 0 || index >= len(sensors) || !sensors[index].supported {
			return 0, false
		}
		return sensors[index].value, true
	}
	var out adlReadings
	if v, ok := get(adlPMLogTempEdge); ok {
		out.tempC, out.tempAvailable = int(v), true
	} else if v, ok := get(adlPMLogTempGFX); ok {
		out.tempC, out.tempAvailable = int(v), true
	}
	if v, ok := get(adlPMLogTempHotspot); ok {
		out.hotspotC, out.hotspotAvailable = int(v), true
	}
	// Board power only. APUs report ADL_PMLOG_ASIC_POWER (23), but on the
	// Ryzen iGPU it read 57-62 W at idle: the whole package, CPU included, so
	// showing it as GPU power would mislead.
	if v, ok := get(adlPMLogBoardPower); ok {
		out.powerW, out.powerAvailable = float64(v), true
	}
	if v, ok := get(adlPMLogClkGFX); ok {
		out.gpuClockMHz = int(v)
		out.clocksAvailable = true
	}
	if v, ok := get(adlPMLogClkMem); ok {
		out.memoryClockMHz = int(v)
		out.clocksAvailable = true
	}
	if v, ok := get(adlPMLogActivityGFX); ok {
		out.utilPct = clampPct(int(v))
		out.utilAvailable = true
	}
	return out
}

func clampPct(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}
