package main

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// ProfileScheduleEntry starts a profile slot on the selected weekdays. The
// slot lasts until the next scheduled point, including across midnight.
type ProfileScheduleEntry struct {
	ProfileName string `json:"profileName"`
	Days        []int  `json:"days"`      // time.Weekday values: Sunday = 0
	StartTime   string `json:"startTime"` // local time, HH:MM
	Enabled     bool   `json:"enabled"`
}

// ProfileScheduleStatus is the scheduler state shown by the Profiles panel.
type ProfileScheduleStatus struct {
	ActiveProfile string `json:"activeProfile"`
	NextProfile   string `json:"nextProfile"`
	NextChange    string `json:"nextChange"`
	LastResult    string `json:"lastResult"`
}

type profileScheduleDecision struct {
	ProfileName    string
	Slot           string
	Start          time.Time
	ProfileChanged bool
	NextProfile    string
	NextChange     time.Time
}

type scheduleOccurrence struct {
	entry int
	start time.Time
	name  string
}

// evaluateProfileSchedule chooses the latest scheduled point at or before now.
// Keeping this pure makes weekday and midnight behavior testable without a
// running llama-swap or a local clock.
func evaluateProfileSchedule(entries []ProfileScheduleEntry, now time.Time) profileScheduleDecision {
	now = now.In(now.Location())
	occurrences := make([]scheduleOccurrence, 0, len(entries)*3)
	for i, entry := range entries {
		if !entry.Enabled || strings.TrimSpace(entry.ProfileName) == "" {
			continue
		}
		hour, minute, ok := parseScheduleTime(entry.StartTime)
		if !ok {
			continue
		}
		days := map[time.Weekday]bool{}
		for _, day := range entry.Days {
			if day >= int(time.Sunday) && day <= int(time.Saturday) {
				days[time.Weekday(day)] = true
			}
		}
		if len(days) == 0 {
			continue
		}
		// A weekly schedule repeats within seven days. The extra day on each
		// side makes exact boundary and time-zone conversions unambiguous.
		for offset := -8; offset <= 8; offset++ {
			date := now.AddDate(0, 0, offset)
			if !days[date.Weekday()] {
				continue
			}
			start := time.Date(date.Year(), date.Month(), date.Day(), hour, minute, 0, 0, now.Location())
			occurrences = append(occurrences, scheduleOccurrence{entry: i, start: start, name: strings.TrimSpace(entry.ProfileName)})
		}
	}
	if len(occurrences) == 0 {
		return profileScheduleDecision{}
	}
	sort.Slice(occurrences, func(i, j int) bool {
		if occurrences[i].start.Equal(occurrences[j].start) {
			return occurrences[i].entry > occurrences[j].entry
		}
		return occurrences[i].start.Before(occurrences[j].start)
	})

	active := -1
	for i := range occurrences {
		if occurrences[i].start.After(now) {
			break
		}
		if active < 0 || occurrences[i].start.After(occurrences[active].start) ||
			(occurrences[i].start.Equal(occurrences[active].start) && occurrences[i].entry > occurrences[active].entry) {
			active = i
		}
	}
	if active < 0 {
		// The search window normally always finds the previous weekly point,
		// but returning the first upcoming point is safer for unusual clocks.
		return profileScheduleDecision{NextProfile: occurrences[0].name, NextChange: occurrences[0].start}
	}
	chosen := occurrences[active]
	decision := profileScheduleDecision{
		ProfileName:    chosen.name,
		Slot:           fmt.Sprintf("%d@%s", chosen.entry, chosen.start.Format(time.RFC3339Nano)),
		Start:          chosen.start,
		ProfileChanged: true,
	}
	firstAt := active
	for firstAt > 0 && occurrences[firstAt-1].start.Equal(chosen.start) {
		firstAt--
	}
	if firstAt > 0 && occurrences[firstAt-1].name == chosen.name {
		decision.ProfileChanged = false
	}

	// Find the next point that changes the effective profile. Points that
	// repeat the current profile are schedule boundaries, but not a switch.
	for i := active + 1; i < len(occurrences); {
		at := occurrences[i].start
		winner := occurrences[i]
		j := i + 1
		for j < len(occurrences) && occurrences[j].start.Equal(at) {
			j++
		}
		if winner.name != chosen.name {
			decision.NextProfile = winner.name
			decision.NextChange = at
			break
		}
		i = j
	}
	return decision
}

func parseScheduleTime(raw string) (int, int, bool) {
	t, err := time.Parse("15:04", strings.TrimSpace(raw))
	if err != nil {
		return 0, 0, false
	}
	return t.Hour(), t.Minute(), true
}

func normalizeSchedule(entry ProfileScheduleEntry) (ProfileScheduleEntry, error) {
	entry.ProfileName = strings.TrimSpace(entry.ProfileName)
	if entry.ProfileName == "" {
		return ProfileScheduleEntry{}, fmt.Errorf("profile name is required")
	}
	hour, minute, ok := parseScheduleTime(entry.StartTime)
	if !ok {
		return ProfileScheduleEntry{}, fmt.Errorf("start time must be HH:MM")
	}
	entry.StartTime = fmt.Sprintf("%02d:%02d", hour, minute)
	seen := map[int]bool{}
	days := make([]int, 0, len(entry.Days))
	for _, day := range entry.Days {
		if day < int(time.Sunday) || day > int(time.Saturday) {
			return ProfileScheduleEntry{}, fmt.Errorf("weekday must be between 0 and 6")
		}
		if !seen[day] {
			seen[day] = true
			days = append(days, day)
		}
	}
	if len(days) == 0 {
		return ProfileScheduleEntry{}, fmt.Errorf("select at least one weekday")
	}
	sort.Ints(days)
	entry.Days = days
	return entry, nil
}

// profileSwitchSafe is the scheduler's no-confirmation gate. It deliberately
// treats every unchecked request and every fit warning as unsafe.
func profileSwitchSafe(preview ProfilePreview) (bool, string) {
	if len(preview.Busy) > 0 {
		b := preview.Busy[0]
		name := b.Name
		if name == "" {
			name = b.ID
		}
		return false, fmt.Sprintf("%s is busy", name)
	}
	if len(preview.BusyUnknown) > 0 {
		return false, fmt.Sprintf("%s's requests couldn't be checked", preview.BusyUnknown[0])
	}
	if len(preview.Problems) > 0 {
		return false, preview.Problems[0]
	}
	for _, gpu := range preview.GPUs {
		if !gpu.Known {
			return false, fmt.Sprintf("GPU %d's available VRAM couldn't be checked", gpu.GPU)
		}
		if !gpu.Fits {
			return false, fmt.Sprintf("GPU %d doesn't have enough VRAM", gpu.GPU)
		}
	}
	return true, ""
}
