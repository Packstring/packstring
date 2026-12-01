package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/estimator"
	fitcheck "github.com/packstring/packstring/internal/fit"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/logstore"
)

// Profile is a named set of model IDs that Packstring can load together.
type Profile struct {
	Name     string   `json:"name"`
	ModelIDs []string `json:"modelIds"`
	Note     string   `json:"note"`
}

// ProfileGPUFit is the estimate for one model on one GPU. FreeMiB is the
// same live snapshot for every fit in a preview.
type ProfileGPUFit struct {
	GPU     int  `json:"gpu"`
	NeedMiB int  `json:"needMiB"`
	FreeMiB int  `json:"freeMiB"`
	PoolMiB int  `json:"poolMiB"`
	Known   bool `json:"known"`
}

// ProfileFit is the input to PreviewProfile. Keeping this separate from the
// hardware/config lookup makes the switching decision pure and testable.
type ProfileFit struct {
	Needs []ProfileGPUFit `json:"needs"`
	Error string          `json:"error"`
}

// ProfileGPUPlan shows the extra VRAM a switch must load after unloading the
// old profile, and the resulting available space on that GPU.
type ProfileGPUPlan struct {
	GPU          int  `json:"gpu"`
	NeedMiB      int  `json:"needMiB"`      // VRAM the models still to load need (kept ones already use theirs)
	FreeMiB      int  `json:"freeMiB"`      // free now
	AvailableMiB int  `json:"availableMiB"` // free once the models to unload are gone
	TargetMiB    int  `json:"targetMiB"`    // all of the profile's models on this GPU
	PoolMiB      int  `json:"poolMiB"`
	Known        bool `json:"known"`
	Fits         bool `json:"fits"` // NeedMiB fits in AvailableMiB
}

// ProfilePreview is shown before any model is unloaded.
type ProfilePreview struct {
	Profile     Profile          `json:"profile"`
	Unload      []string         `json:"unload"`
	Keep        []string         `json:"keep"`
	Load        []string         `json:"load"`
	GPUs        []ProfileGPUPlan `json:"gpus"`
	Busy        []BusyModel      `json:"busy"`
	BusyUnknown []string         `json:"busyUnknown"`
	Problems    []string         `json:"problems"`
	Token       string           `json:"token"`
}

// ProfileAction is one unload/load attempt made by Switch.
type ProfileAction struct {
	Model   string `json:"model"`
	Action  string `json:"action"` // unload | load
	Started bool   `json:"started"`
	Error   string `json:"error"`
}

// ProfileSwitchResult reports each model operation. Loads are asynchronous in
// LanesService, so Started means llama-swap accepted the load request; the
// lanes page then shows its normal per-model progress.
type ProfileSwitchResult struct {
	Name    string          `json:"name"`
	Preview ProfilePreview  `json:"preview"`
	Actions []ProfileAction `json:"actions"`
	Error   string          `json:"error"`
}

// PreviewProfile is the pure switching plan. A model already in the profile
// is kept; models outside it are unloaded first; the rest are loaded after.
func PreviewProfile(profile Profile, running []string, busy []BusyModel, fits map[string]ProfileFit) ProfilePreview {
	out := ProfilePreview{Profile: cloneProfile(profile)}
	wanted := map[string]bool{}
	for _, id := range profile.ModelIDs {
		if id != "" && !wanted[id] {
			wanted[id] = true
		}
	}
	runningSet := map[string]bool{}
	for _, id := range running {
		if id != "" {
			runningSet[id] = true
		}
	}
	for id := range runningSet {
		if wanted[id] {
			out.Keep = append(out.Keep, id)
		} else {
			out.Unload = append(out.Unload, id)
		}
	}
	for _, id := range profile.ModelIDs {
		if id != "" && !runningSet[id] && !slices.Contains(out.Load, id) {
			out.Load = append(out.Load, id)
		}
	}
	sort.Strings(out.Keep)
	sort.Strings(out.Unload)

	for _, b := range busy {
		if slices.Contains(out.Unload, b.ID) {
			out.Busy = append(out.Busy, b)
		}
	}
	for _, id := range profile.ModelIDs {
		if !wanted[id] {
			continue
		}
		fit, ok := fits[id]
		if !ok || fit.Error != "" {
			addProfileProblem(&out, id, fit.Error)
			continue
		}
		for _, n := range fit.Needs {
			if !n.Known {
				addProfileProblem(&out, id, "live VRAM is unavailable")
				continue
			}
			profileGPUPlan(&out, n).TargetMiB += n.NeedMiB
		}
	}
	for _, id := range out.Unload {
		if fit, ok := fits[id]; ok && fit.Error == "" {
			// An unloaded model's estimate becomes available to the new profile.
			for _, n := range fit.Needs {
				if !n.Known {
					addProfileProblem(&out, id, "live VRAM is unavailable")
					continue
				}
				plan := profileGPUPlan(&out, n)
				plan.AvailableMiB += n.NeedMiB
			}
		} else if !ok || fit.Error != "" {
			// We can still describe the switch, but cannot safely claim it fits.
			addProfileProblem(&out, id, fits[id].Error)
		}
	}
	for _, id := range out.Load {
		fit, ok := fits[id]
		if !ok || fit.Error != "" {
			addProfileProblem(&out, id, fit.Error)
			continue
		}
		for _, n := range fit.Needs {
			if !n.Known {
				addProfileProblem(&out, id, "live VRAM is unavailable")
				continue
			}
			plan := profileGPUPlan(&out, n)
			plan.NeedMiB += n.NeedMiB
		}
	}
	for i := range out.GPUs {
		p := &out.GPUs[i]
		p.Fits = p.NeedMiB <= p.AvailableMiB && (p.PoolMiB <= 0 || p.TargetMiB <= p.PoolMiB)
		if !p.Fits {
			out.Problems = append(out.Problems, fmt.Sprintf("GPU %d needs %.1f GiB but only %.1f GiB is available after unloads", p.GPU, gib(p.NeedMiB), gib(p.AvailableMiB)))
		}
	}
	return out
}

func cloneProfile(p Profile) Profile {
	p.ModelIDs = append([]string(nil), p.ModelIDs...)
	return p
}

func profileGPUPlan(out *ProfilePreview, n ProfileGPUFit) *ProfileGPUPlan {
	for i := range out.GPUs {
		if out.GPUs[i].GPU == n.GPU {
			if out.GPUs[i].PoolMiB == 0 || (n.PoolMiB > 0 && n.PoolMiB < out.GPUs[i].PoolMiB) {
				out.GPUs[i].PoolMiB = n.PoolMiB
			}
			return &out.GPUs[i]
		}
	}
	out.GPUs = append(out.GPUs, ProfileGPUPlan{GPU: n.GPU, FreeMiB: n.FreeMiB, AvailableMiB: n.FreeMiB, PoolMiB: n.PoolMiB, Known: n.Known})
	return &out.GPUs[len(out.GPUs)-1]
}

func addProfileProblem(out *ProfilePreview, id, detail string) {
	if detail == "" {
		detail = "VRAM estimate is unavailable"
	}
	problem := id + ": " + detail
	if !slices.Contains(out.Problems, problem) {
		out.Problems = append(out.Problems, problem)
	}
}

// ProfilesService stores profiles and coordinates safe, previewed switches.
type ProfilesService struct {
	st       *settingsStore
	sup      *SupervisorService
	lanes    *LanesService
	models   *ModelsService
	mu       sync.Mutex
	reviewed map[string]string

	scheduleMu          sync.Mutex
	scheduleCancel      context.CancelFunc
	scheduleWG          sync.WaitGroup
	lastScheduleSlot    string
	ignoredScheduleSlot string
	scheduleStatus      ProfileScheduleStatus
}

func NewProfilesService(st *settingsStore, sup *SupervisorService, lanes *LanesService, models *ModelsService) *ProfilesService {
	return &ProfilesService{st: st, sup: sup, lanes: lanes, models: models, reviewed: map[string]string{}}
}

// ServiceStartup starts the minute-by-minute schedule loop.
func (s *ProfilesService) ServiceStartup(context.Context, application.ServiceOptions) error {
	ctx, cancel := context.WithCancel(context.Background())
	s.scheduleMu.Lock()
	s.scheduleCancel = cancel
	s.scheduleMu.Unlock()
	s.scheduleWG.Add(1)
	go func() {
		defer s.scheduleWG.Done()
		s.checkSchedule(time.Now())
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				s.checkSchedule(now)
			}
		}
	}()
	return nil
}

// ServiceShutdown stops the scheduler before the app tears down its services.
func (s *ProfilesService) ServiceShutdown() error {
	s.scheduleMu.Lock()
	if s.scheduleCancel != nil {
		s.scheduleCancel()
		s.scheduleCancel = nil
	}
	s.scheduleMu.Unlock()
	s.scheduleWG.Wait()
	return nil
}

// List returns the saved profiles in their settings order.
func (s *ProfilesService) List() []Profile {
	set := s.st.get()
	out := make([]Profile, len(set.Profiles))
	for i, p := range set.Profiles {
		out[i] = cloneProfile(p)
	}
	return out
}

// Save creates or replaces a profile with the same name.
func (s *ProfilesService) Save(profile Profile) error {
	profile.Name = strings.TrimSpace(profile.Name)
	profile.Note = strings.TrimSpace(profile.Note)
	if profile.Name == "" {
		return errors.New("profile name is required")
	}
	seen := map[string]bool{}
	ids := make([]string, 0, len(profile.ModelIDs))
	for _, id := range profile.ModelIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	profile.ModelIDs = ids
	_, err := s.st.update(func(set *Settings) {
		for i := range set.Profiles {
			if strings.EqualFold(set.Profiles[i].Name, profile.Name) {
				set.Profiles[i] = cloneProfile(profile)
				return
			}
		}
		set.Profiles = append(set.Profiles, cloneProfile(profile))
	})
	if err == nil {
		s.mu.Lock()
		delete(s.reviewed, profileKey(profile.Name))
		s.mu.Unlock()
	}
	return err
}

// Delete removes a saved profile. It does not unload any model.
func (s *ProfilesService) Delete(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("profile name is required")
	}
	_, err := s.st.update(func(set *Settings) {
		set.Profiles = slices.DeleteFunc(set.Profiles, func(p Profile) bool { return strings.EqualFold(p.Name, name) })
		set.Schedules = slices.DeleteFunc(set.Schedules, func(e ProfileScheduleEntry) bool { return strings.EqualFold(e.ProfileName, name) })
	})
	if err == nil {
		s.mu.Lock()
		delete(s.reviewed, profileKey(name))
		s.mu.Unlock()
	}
	return err
}

// Schedules returns saved schedule entries in their settings order.
func (s *ProfilesService) Schedules() []ProfileScheduleEntry {
	set := s.st.get()
	out := make([]ProfileScheduleEntry, len(set.Schedules))
	for i, entry := range set.Schedules {
		out[i] = entry
		out[i].Days = append([]int(nil), entry.Days...)
	}
	return out
}

// SaveSchedule creates or replaces an entry. Pass -1 to append.
func (s *ProfilesService) SaveSchedule(index int, entry ProfileScheduleEntry) error {
	entry, err := normalizeSchedule(entry)
	if err != nil {
		return err
	}
	if _, ok := s.profile(entry.ProfileName); !ok {
		return fmt.Errorf("profile %q was not found", entry.ProfileName)
	}
	_, err = s.st.update(func(set *Settings) {
		if index >= 0 && index < len(set.Schedules) {
			set.Schedules[index] = entry
			return
		}
		set.Schedules = append(set.Schedules, entry)
	})
	return err
}

// DeleteSchedule removes a schedule entry; it never changes loaded models.
func (s *ProfilesService) DeleteSchedule(index int) error {
	// Check the index inside the update, under its lock, so a change made
	// meanwhile can't make it out of range.
	var notFound bool
	_, err := s.st.update(func(set *Settings) {
		if index < 0 || index >= len(set.Schedules) {
			notFound = true
			return
		}
		set.Schedules = slices.Delete(set.Schedules, index, index+1)
	})
	if notFound {
		return errors.New("schedule entry was not found")
	}
	return err
}

// ScheduleStatus returns the current slot, next profile change, and last
// scheduler result. The timestamps are RFC3339 strings for a simple TS API.
func (s *ProfilesService) ScheduleStatus() ProfileScheduleStatus {
	s.scheduleMu.Lock()
	defer s.scheduleMu.Unlock()
	return s.scheduleStatus
}

// Preview builds the live plan without changing llama-swap or settings.
func (s *ProfilesService) Preview(name string) (ProfilePreview, error) {
	preview, err := s.makePreview(name)
	if err != nil {
		return ProfilePreview{}, err
	}
	s.mu.Lock()
	if s.reviewed == nil {
		s.reviewed = map[string]string{}
	}
	s.reviewed[profileKey(name)] = preview.Token
	s.mu.Unlock()
	return preview, nil
}

// Switch performs the reviewed plan: unloads first, then requests each load.
// Busy models are never cut off unless confirmBusy is true.
func (s *ProfilesService) Switch(name string, confirmBusy bool) (ProfileSwitchResult, error) {
	result, err := s.switchProfile(name, confirmBusy, true)
	return result, err
}

func (s *ProfilesService) switchProfile(name string, confirmBusy, manual bool) (ProfileSwitchResult, error) {
	preview, err := s.makePreview(name)
	result := ProfileSwitchResult{Name: name, Preview: preview}
	if err != nil {
		return result, err
	}
	s.mu.Lock()
	reviewed := s.reviewed[profileKey(name)]
	if reviewed != preview.Token {
		s.mu.Unlock()
		result.Error = "the live state changed; preview this profile again before switching"
		return result, errors.New(result.Error)
	}
	delete(s.reviewed, profileKey(name))
	s.mu.Unlock()
	if len(preview.Problems) > 0 {
		result.Error = strings.Join(preview.Problems, "; ")
		return result, errors.New(result.Error)
	}
	if (len(preview.Busy) > 0 || len(preview.BusyUnknown) > 0) && !confirmBusy {
		result.Error = "a model that is busy (or couldn't be checked) would be unloaded; confirm to go ahead"
		return result, errors.New(result.Error)
	}
	for _, id := range preview.Unload {
		a := ProfileAction{Model: id, Action: "unload"}
		if err := s.lanes.Unload(id); err != nil {
			a.Error = err.Error()
			result.Actions = append(result.Actions, a)
			result.Error = "unload failed; no new models were started"
			return result, errors.New(result.Error + ": " + a.Error)
		}
		a.Started = true
		result.Actions = append(result.Actions, a)
	}
	for _, id := range preview.Load {
		a := ProfileAction{Model: id, Action: "load"}
		if err := s.lanes.Load(id); err != nil {
			a.Error = err.Error()
			result.Error = "load failed"
		} else {
			a.Started = true
		}
		result.Actions = append(result.Actions, a)
	}
	if manual {
		s.rememberManualSwitch()
	}
	return result, nil
}

func (s *ProfilesService) rememberManualSwitch() {
	decision := evaluateProfileSchedule(s.Schedules(), time.Now())
	if decision.Slot == "" {
		return
	}
	s.scheduleMu.Lock()
	s.ignoredScheduleSlot = decision.Slot
	s.scheduleMu.Unlock()
}

func (s *ProfilesService) checkSchedule(now time.Time) {
	decision := evaluateProfileSchedule(s.Schedules(), now)
	s.scheduleMu.Lock()
	if decision.NextChange.IsZero() {
		s.scheduleStatus.ActiveProfile = decision.ProfileName
		s.scheduleStatus.NextProfile = ""
		s.scheduleStatus.NextChange = ""
	} else {
		s.scheduleStatus.ActiveProfile = decision.ProfileName
		s.scheduleStatus.NextProfile = decision.NextProfile
		s.scheduleStatus.NextChange = decision.NextChange.Format(time.RFC3339)
	}
	slotAlreadyHandled := decision.Slot != "" && (decision.Slot == s.lastScheduleSlot || decision.Slot == s.ignoredScheduleSlot)
	firstCheck := s.lastScheduleSlot == "" && s.ignoredScheduleSlot == ""
	s.scheduleMu.Unlock()
	if decision.ProfileName == "" || slotAlreadyHandled {
		return
	}
	if !decision.ProfileChanged && !firstCheck {
		s.scheduleMu.Lock()
		s.lastScheduleSlot = decision.Slot
		s.scheduleMu.Unlock()
		return
	}

	preview, err := s.Preview(decision.ProfileName)
	if err != nil {
		s.scheduleWaiting(decision, err.Error())
		return
	}
	if safe, reason := profileSwitchSafe(preview); !safe {
		s.scheduleWaiting(decision, reason)
		return
	}
	result, err := s.switchProfile(decision.ProfileName, false, false)
	if err != nil || result.Error != "" {
		if err == nil {
			err = errors.New(result.Error)
		}
		s.scheduleWaiting(decision, err.Error())
		return
	}
	s.scheduleMu.Lock()
	s.lastScheduleSlot = decision.Slot
	s.ignoredScheduleSlot = ""
	s.scheduleStatus.LastResult = fmt.Sprintf("switched to %s at %s", decision.ProfileName, decision.Start.Format("15:04"))
	s.scheduleMu.Unlock()
	logEvent("", logstore.Info, "Scheduled switch to %s", decision.ProfileName)
}

func (s *ProfilesService) scheduleWaiting(decision profileScheduleDecision, reason string) {
	s.scheduleMu.Lock()
	s.scheduleStatus.LastResult = "waiting: " + reason
	s.scheduleMu.Unlock()
	logEvent("", logstore.Warn, "Scheduled switch to %s waiting: %s", decision.ProfileName, reason)
}

func (s *ProfilesService) makePreview(name string) (ProfilePreview, error) {
	profile, ok := s.profile(name)
	if !ok {
		return ProfilePreview{}, fmt.Errorf("profile %q was not found", name)
	}
	fits, err := s.profileFits()
	if err != nil {
		return ProfilePreview{}, err
	}
	busy, unknown, busyErr := s.lanes.busyState()
	preview := PreviewProfile(profile, s.lanes.RunningIDs(), busy, fits)
	if busyErr != nil && len(preview.Unload) > 0 {
		addProfileProblem(&preview, "busy-check", "couldn't verify active requests: "+busyErr.Error())
	}
	for _, id := range unknown {
		if slices.Contains(preview.Unload, id) {
			// Not a problem that blocks the switch: like a busy model, the
			// user confirms (Switch needs confirmBusy).
			preview.BusyUnknown = append(preview.BusyUnknown, id)
		}
	}
	sort.Strings(preview.BusyUnknown)
	preview.Token = profilePreviewToken(preview)
	return preview, nil
}

// profilePreviewToken fingerprints what the user agreed to: which models
// unload, stay and load, which are busy or unchecked, and whether each GPU
// fits. Live numbers (free MiB, request counts, problem wording with sizes)
// change every second, so they're left out or Switch would never match.
func profilePreviewToken(preview ProfilePreview) string {
	busy := make([]string, 0, len(preview.Busy))
	for _, b := range preview.Busy {
		busy = append(busy, b.ID)
	}
	fits := make([]string, 0, len(preview.GPUs))
	for _, g := range preview.GPUs {
		fits = append(fits, fmt.Sprintf("%d:%v:%v", g.GPU, g.Known, g.Fits))
	}
	stable := struct {
		Profile          Profile
		Unload, Keep     []string
		Load, Busy, Fits []string
		BusyUnknown      []string
		HasProblems      bool
	}{preview.Profile, preview.Unload, preview.Keep, preview.Load, busy, fits, preview.BusyUnknown, len(preview.Problems) > 0}
	b, _ := json.Marshal(stable)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func profileKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

func (s *ProfilesService) profile(name string) (Profile, bool) {
	for _, p := range s.List() {
		if strings.EqualFold(p.Name, strings.TrimSpace(name)) {
			return p, true
		}
	}
	return Profile{}, false
}

func (s *ProfilesService) profileFits() (map[string]ProfileFit, error) {
	info := s.sup.Info()
	if info.Config == "" {
		return nil, errors.New("no config file: check Settings")
	}
	d, err := configstore.New(info.Config).Load()
	if err != nil {
		return nil, err
	}
	models, err := configstore.Models(d.Text)
	if err != nil {
		return nil, err
	}
	view := s.lanes.Get()
	if view.Error != "" {
		return nil, errors.New(view.Error)
	}
	byID := map[string]lanes.Model{}
	add := func(ms []lanes.Model) {
		for _, m := range ms {
			byID[m.ID] = m
		}
	}
	for _, l := range view.Lanes {
		add(l.Models)
	}
	add(view.Split)
	add(view.Unpinned)
	gpus := s.lanes.gpuInfo()
	byGPU := map[int]gpu.GPU{}
	for _, g := range gpus {
		byGPU[g.Index] = g
	}
	free := map[int]int{}
	freeKnown := map[int]bool{}
	if samples, sampleErr := s.lanes.gpus.Sample(); sampleErr == nil {
		for _, sample := range samples {
			free[sample.Index] = sample.FreeMiB
			freeKnown[sample.Index] = true
		}
	}
	result := map[string]ProfileFit{}
	for _, m := range models {
		lm, ok := byID[m.ID]
		if !ok || !lm.Cmd.LlamaServer || len(lm.GPUs) == 0 {
			result[m.ID] = ProfileFit{Error: "GPU placement is unknown"}
			continue
		}
		split, splitOK := profileSplit(lm.Cmd.TensorSplit)
		if !splitOK {
			result[m.ID] = ProfileFit{Error: "tensor split is invalid"}
			continue
		}
		est, estimateErr := estimator.Estimate(estimator.Request{Model: lm.Cmd.Model, MMProj: lm.Cmd.MMProj, Ctx: lm.Cmd.Ctx,
			KVTypeK: profileKV(lm.Cmd.KV), KVTypeV: profileKV(lm.Cmd.KVV), FlashAttn: lm.Cmd.FlashAttn != "off", Split: split})
		if estimateErr != nil {
			result[m.ID] = ProfileFit{Error: "estimate: " + estimateErr.Error()}
			continue
		}
		fit := ProfileFit{}
		selected := make([]gpu.GPU, 0, len(lm.GPUs))
		for _, gi := range lm.GPUs {
			g, ok := byGPU[gi]
			if !ok {
				fit.Error = "GPU placement estimate is incomplete"
				break
			}
			selected = append(selected, g)
		}
		if fit.Error != "" {
			result[m.ID] = fit
			continue
		}
		checked := s.models.fitFor(selected, est.PerGPUMiB, split, lm.Cmd.Ctx, lm.Cmd.MMProj != "", false, library.FrameworkOf(lm.Cmd.Binary))
		if checked.Error != "" {
			fit.Error = checked.Error
		}
		for i, gi := range lm.GPUs {
			g, ok := byGPU[gi]
			if !ok || i >= len(checked.GPUs) {
				fit.Error = "GPU placement estimate is incomplete"
				break
			}
			row := checked.GPUs[i]
			need := row.NeededMiB
			pool := g.TotalMiB - s.lanes.headroom(g)
			fit.Needs = append(fit.Needs, ProfileGPUFit{GPU: gi, NeedMiB: need, FreeMiB: free[gi], PoolMiB: pool, Known: freeKnown[gi]})
			if row.Verdict == fitcheck.WontFit {
				fit.Error = fmt.Sprintf("%s", fitFailureMessage(checked))
				break
			}
		}
		if fit.Error == "" && len(fit.Needs) == 0 {
			fit.Error = "no GPU estimate"
		}
		result[m.ID] = fit
	}
	return result, nil
}

func profileKV(v string) string {
	if v == "" {
		return "f16"
	}
	return v
}

func profileSplit(raw string) ([]int, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, true
	}
	var out []int
	for _, part := range strings.Split(raw, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n <= 0 {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}
