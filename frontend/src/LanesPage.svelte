<script lang="ts">
  import GpuTelemetry from './GpuTelemetry.svelte';
  import VendorTag from './VendorTag.svelte';
  import { onMount } from 'svelte';
  import { GPUService, LanesService, ModelsService, ProfilesService } from '../bindings/github.com/packstring/packstring';
  import type { GPUPlacementSetting, LanesView } from '../bindings/github.com/packstring/packstring/models';
  import type { Profile, ProfilePreview, ProfileScheduleEntry, ProfileScheduleStatus, ProfileSwitchResult } from '../bindings/github.com/packstring/packstring/models';
  import type { Model } from '../bindings/github.com/packstring/packstring/internal/lanes/models';
  import type { GPU, Sample } from '../bindings/github.com/packstring/packstring/internal/gpu/models';
  import type { ConfigPreview } from '../bindings/github.com/packstring/packstring/models';
  import { guardSave } from './saveGuardState.svelte';
  import ConfigDiff from './ConfigDiff.svelte';
  import TuneSettings from './TuneSettings.svelte';

  let {
    onOpenConfig,
    onAddModel,
    onOpenLogs,
  }: { onOpenConfig?: () => void; onAddModel?: (gpu: number) => void; onOpenLogs?: (model: string) => void } = $props();

  let view = $state<LanesView | null>(null);
  const diagOf = (id: string) => view?.diagnoses?.[id];
  let samples: Record<number, Sample> = $state({});
  let busy: Record<string, boolean> = $state({});
  let actionError = $state('');
  let firstLoad = $state(true);
  let now = $state(Date.now());
  let preferenceError = $state('');
  let preferenceMessage = $state('');
  let preferenceBusy = $state(false);
  // Edits live here, not in `view`: refresh() replaces `view` every 2 seconds.
  let drafts = $state<Record<string, { headroomMiB: number; allowIntegrated: boolean }>>({});

  function settingKey(s: GPUPlacementSetting) {
    return s.identity.uuid || s.identity.pci || s.identity.name;
  }

  async function refresh() {
    try {
      const [v, s] = await Promise.all([LanesService.Get(), GPUService.Sample()]);
      view = v;
      for (const setting of v?.gpuSettings ?? []) {
        const k = settingKey(setting);
        if (!(k in drafts)) drafts[k] = { headroomMiB: setting.headroomMiB, allowIntegrated: setting.allowIntegrated };
      }
      samples = Object.fromEntries((s ?? []).map((x) => [x.index, x]));
    } catch (e) {
      actionError = String(e);
    } finally {
      firstLoad = false;
    }
  }

  async function saveGPUPreference(setting: GPUPlacementSetting) {
    preferenceBusy = true;
    preferenceError = '';
    preferenceMessage = '';
    try {
      const k = settingKey(setting);
      const d = drafts[k];
      const mib = Math.round(Number(d.headroomMiB));
      await LanesService.SaveGPUPreference(setting.identity, mib, d.allowIntegrated);
      preferenceMessage = `Saved headroom for ${setting.gpu.name}.`;
      delete drafts[k];
      await refresh();
    } catch (e) {
      preferenceError = String(e);
    } finally {
      preferenceBusy = false;
    }
  }

  onMount(() => {
    refresh();
    refreshProfiles();
    const refreshTimer = setInterval(refresh, 2000);
    const scheduleTimer = setInterval(refreshProfiles, 10000);
    const clockTimer = setInterval(() => (now = Date.now()), 1000);
    return () => {
      clearInterval(refreshTimer);
      clearInterval(scheduleTimer);
      clearInterval(clockTimer);
    };
  });

  async function act(m: Model, fn: (id: string) => Promise<void>) {
    busy[m.id] = true;
    actionError = '';
    try {
      await fn(m.id);
      await refresh();
    } catch (e) {
      actionError = `${m.id}: ${e}`;
    } finally {
      busy[m.id] = false;
    }
  }

  // ---- moving models between lanes (drag and drop, or the Move menu) ------
  const DRAG_TYPE = 'application/x-packstring-model';
  let dragging = $state<{ id: string; from: number | null } | null>(null);
  let dropTarget = $state<number | null>(null);
  let moving = $state<string | null>(null);
  let moveNote = $state('');
  let savingPreview = $state(false);
  let pendingPreview = $state<{ kind: 'move' | 'remove' | 'fix'; id: string; gpu: number | null; preview: ConfigPreview } | null>(null);
  let tuningModelID = $state<string | null>(null);

  // ---- workload profiles --------------------------------------------------
  let profiles = $state<Profile[]>([]);
  let profileName = $state('');
  let profileNote = $state('');
  let profileError = $state('');
  let profileMessage = $state('');
  let profileBusy = $state(false);
  let editingProfile = $state<Record<string, string[]>>({});
  let pendingProfile = $state<ProfilePreview | null>(null);
  let confirmBusy = $state(false);
  let schedules = $state<ProfileScheduleEntry[]>([]);
  let scheduleStatus = $state<ProfileScheduleStatus>({ activeProfile: '', nextProfile: '', nextChange: '', lastResult: '' });
  let scheduleProfile = $state('');
  let scheduleTime = $state('07:00');
  let scheduleDays = $state<number[]>([1, 2, 3, 4, 5]);
  let scheduleEnabled = $state(true);
  let editingSchedule = $state(-1);

  const dayNames = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];

  async function refreshProfiles() {
    try {
      const [saved, savedSchedules, status] = await Promise.all([ProfilesService.List(), ProfilesService.Schedules(), ProfilesService.ScheduleStatus()]);
      profiles = saved ?? [];
      schedules = savedSchedules ?? [];
      scheduleStatus = status ?? { activeProfile: '', nextProfile: '', nextChange: '', lastResult: '' };
      if (profiles.length && !profiles.some((p) => p.name === scheduleProfile)) scheduleProfile = profiles[0].name;
      profileError = '';
    } catch (e) {
      profileError = String(e);
    }
  }

  function toggleScheduleDay(day: number, checked: boolean) {
    const days = scheduleDays.filter((x) => x !== day);
    if (checked) days.push(day);
    scheduleDays = days.sort((a, b) => a - b);
  }

  function editSchedule(index: number) {
    const entry = schedules[index];
    if (!entry) return;
    scheduleProfile = entry.profileName;
    scheduleTime = entry.startTime;
    scheduleDays = [...(entry.days ?? [])];
    scheduleEnabled = entry.enabled;
    editingSchedule = index;
  }

  function cancelScheduleEdit() {
    editingSchedule = -1;
    scheduleDays = [1, 2, 3, 4, 5];
    scheduleEnabled = true;
  }

  async function saveSchedule() {
    if (!scheduleProfile || scheduleDays.length === 0) {
      profileError = 'Choose a profile and at least one weekday.';
      return;
    }
    profileBusy = true;
    profileError = '';
    try {
      await ProfilesService.SaveSchedule(editingSchedule, { profileName: scheduleProfile, days: scheduleDays, startTime: scheduleTime, enabled: scheduleEnabled });
      profileMessage = editingSchedule < 0 ? 'Schedule added.' : 'Schedule updated.';
      cancelScheduleEdit();
      await refreshProfiles();
    } catch (e) {
      profileError = String(e);
    } finally {
      profileBusy = false;
    }
  }

  async function deleteSchedule(index: number) {
    profileBusy = true;
    profileError = '';
    try {
      await ProfilesService.DeleteSchedule(index);
      if (editingSchedule === index) cancelScheduleEdit();
      else if (editingSchedule > index) editingSchedule -= 1;
      profileMessage = 'Schedule removed.';
      await refreshProfiles();
    } catch (e) {
      profileError = String(e);
    } finally {
      profileBusy = false;
    }
  }

  function scheduleTimeLabel(value: string) {
    const date = new Date(value);
    return Number.isNaN(date.getTime()) ? value : date.toLocaleString([], { weekday: 'short', hour: '2-digit', minute: '2-digit' });
  }

  async function createProfile() {
    const name = profileName.trim();
    if (!name) {
      profileError = 'Enter a profile name.';
      return;
    }
    profileBusy = true;
    profileError = '';
    try {
      const ids = (await LanesService.RunningIDs()) ?? [];
      await ProfilesService.Save({ name, modelIds: ids, note: profileNote.trim() });
      profileName = '';
      profileNote = '';
      profileMessage = `Saved ${name}.`;
      await refreshProfiles();
    } catch (e) {
      profileError = String(e);
    } finally {
      profileBusy = false;
    }
  }

  function selectedProfile(p: Profile) {
    return editingProfile[p.name] ?? [...(p.modelIds ?? [])];
  }

  function toggleProfileModel(p: Profile, id: string, checked: boolean) {
    const ids = selectedProfile(p).filter((x) => x !== id);
    if (checked) ids.push(id);
    editingProfile = { ...editingProfile, [p.name]: ids };
  }

  async function saveEditedProfile(p: Profile) {
    profileBusy = true;
    profileError = '';
    try {
      await ProfilesService.Save({ ...p, modelIds: selectedProfile(p) });
      profileMessage = `Saved ${p.name}.`;
      await refreshProfiles();
    } catch (e) {
      profileError = String(e);
    } finally {
      profileBusy = false;
    }
  }

  async function deleteProfile(p: Profile) {
    profileBusy = true;
    profileError = '';
    try {
      await ProfilesService.Delete(p.name);
      profileMessage = `Deleted ${p.name}.`;
      await refreshProfiles();
    } catch (e) {
      profileError = String(e);
    } finally {
      profileBusy = false;
    }
  }

  async function previewProfile(name: string) {
    profileBusy = true;
    profileError = '';
    profileMessage = '';
    try {
      pendingProfile = await ProfilesService.Preview(name);
      confirmBusy = false;
    } catch (e) {
      profileError = String(e);
    } finally {
      profileBusy = false;
    }
  }

  async function switchProfile() {
    const pending = pendingProfile;
    if (!pending) return;
    profileBusy = true;
    profileError = '';
    try {
      const result: ProfileSwitchResult = await ProfilesService.Switch(pending.profile.name, confirmBusy);
      const failures = (result.actions ?? []).filter((a) => a.error).map((a) => `${a.model}: ${a.error}`);
      profileMessage = failures.length ? `Started with errors: ${failures.join('; ')}` : `Switching to ${pending.profile.name}.`;
      pendingProfile = null;
      await refresh();
    } catch (e) {
      profileError = String(e);
    } finally {
      profileBusy = false;
    }
  }

  // A model "sits" on a lane when it's pinned to exactly that GPU.
  const laneOf = (m: Model) => ((m.gpus?.length ?? 0) === 1 ? m.gpus![0] : null);
  const movable = (m: Model) => m.cmd.llamaServer;

  async function move(m: Model, gpu: number) {
    if (laneOf(m) === gpu) return;
    moving = m.id;
    moveNote = '';
    actionError = '';
    try {
      const preview = await ModelsService.PreviewMove(m.id, gpu);
      if (preview.current === preview.text) {
        moveNote = `${m.name || m.id}: ${(preview.notes ?? []).join('; ')}`;
        moving = null;
        await refresh();
      } else {
        pendingPreview = { kind: 'move', id: m.id, gpu, preview };
      }
    } catch (e) {
      actionError = `${m.id}: ${e}`;
      moving = null;
    }
  }

  async function fixDevice(m: Model) {
    moving = m.id;
    actionError = '';
    try {
      const preview = await ModelsService.PreviewFixDevice(m.id);
      pendingPreview = { kind: 'fix', id: m.id, gpu: null, preview };
    } catch (e) {
      actionError = `${m.id}: ${e}`;
      moving = null;
    }
  }

  // ---- removing a model from config.yaml ----------------------------------
  let confirmRemove = $state<string | null>(null);
  let removing = $state<string | null>(null);

  async function remove(m: Model) {
    confirmRemove = null;
    removing = m.id;
    moveNote = '';
    actionError = '';
    try {
      const preview = await ModelsService.PreviewRemove(m.id);
      pendingPreview = { kind: 'remove', id: m.id, gpu: null, preview };
    } catch (e) {
      actionError = `${m.id}: ${e}`;
      removing = null;
    }
  }

  async function savePreview() {
    const pending = pendingPreview;
    if (!pending) return;
    savingPreview = true;
    try {
      const what = pending.kind === 'move' ? `Moving ${pending.id}` : pending.kind === 'fix' ? `Fixing GPU device names for ${pending.id}` : `Removing ${pending.id}`;
      if (!(await guardSave(what))) return;
      if (pending.kind === 'move') {
        const r = await ModelsService.SaveMove(pending.id, pending.gpu!, pending.preview);
        if (r.moved) moveNote = `${pending.id} → ${gpuByIndex[pending.gpu!]?.name}: ${(r.notes ?? []).join('; ')}`;
        else actionError = `${pending.id}: ${r.error}`;
      } else if (pending.kind === 'fix') {
        const r = await ModelsService.SaveFixDevice(pending.id, pending.preview);
        if (r.moved) moveNote = `${pending.id}: ${(r.notes ?? []).join('; ')}`;
        else actionError = `${pending.id}: ${r.error}`;
      } else {
        const r = await ModelsService.SaveRemove(pending.id, pending.preview);
        if (r.removed) moveNote = `Removed ${pending.id}. Its file is still on disk; Config → History can undo this.`;
        else actionError = `${pending.id}: ${r.error}`;
      }
      pendingPreview = null;
      moving = null;
      removing = null;
      await refresh();
    } catch (e) {
      actionError = `${pending.id}: ${e}`;
    } finally {
      savingPreview = false;
    }
  }

  function cancelPreview() {
    pendingPreview = null;
    moving = null;
    removing = null;
  }

  function onDragStart(e: DragEvent, m: Model) {
    if (!e.dataTransfer || !movable(m)) return;
    e.dataTransfer.setData(DRAG_TYPE, m.id);
    e.dataTransfer.effectAllowed = 'move';
    dragging = { id: m.id, from: laneOf(m) };
  }
  function onDragOver(e: DragEvent, gpu: number) {
    if (!dragging || dragging.from === gpu) return;
    e.preventDefault(); // allow the drop
    if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
    dropTarget = gpu;
  }
  function onDrop(e: DragEvent, gpu: number) {
    e.preventDefault();
    const id = e.dataTransfer?.getData(DRAG_TYPE) || dragging?.id;
    const m = allModels.find((x) => x.id === id);
    dragging = null;
    dropTarget = null;
    if (m) move(m, gpu);
  }
  const allModels = $derived([
    ...(view?.lanes ?? []).flatMap((l) => l.models ?? []),
    ...(view?.split ?? []),
    ...(view?.unpinned ?? []),
  ]);

  const gib = (mib: number) => (mib / 1024).toFixed(1);
  const calibrationDelta = (m: Model) => m.estimatedMiB ? Math.abs(m.measuredMiB - m.estimatedMiB) / m.estimatedMiB : 0;
  const gpuByIndex = $derived(Object.fromEntries((view?.lanes ?? []).map((l) => [l.gpu.index, l.gpu])) as Record<number, GPU>);
  // The GPUs any split model uses, in lane order, for the split box's tags.
  const splitGPUs = $derived.by(() => {
    const used = new Set((view?.split ?? []).flatMap((m) => m.gpus ?? []));
    return (view?.lanes ?? []).map((l) => l.gpu).filter((g) => used.has(g.index));
  });
  const pct = (g: GPU) => {
    const s = samples[g.index];
    return s && g.totalMiB ? Math.min(100, (s.usedMiB / g.totalMiB) * 100) : 0;
  };
  const loaded = (m: Model) => m.state === 'ready' || m.state === 'starting';
  const stateLabel = (m: Model) => m.state || 'stopped';
  const loadStages = ['starting', 'loading-weights', 'allocating-kv-cache', 'warming-up', 'ready'];
  const loadStageIndex = (m: Model) => Math.max(0, loadStages.indexOf(m.loadStage || 'starting'));
  const loadStageLabel = (m: Model) => {
    switch (m.loadStage) {
      case 'loading-weights':
        return 'Loading weights…';
      case 'allocating-kv-cache':
        return 'Allocating KV cache…';
      case 'warming-up':
        return 'Warming up…';
      case 'ready':
        return 'Ready';
      default:
        return 'Starting…';
    }
  };
  const elapsed = (m: Model) => {
    const started = Date.parse(m.loadStartedAt || '');
    // Go's zero time ("0001-01-01T00:00:00Z") parses to a large negative number.
    if (!Number.isFinite(started) || started <= 0) return '0s';
    return `${Math.max(0, Math.floor((now - started) / 1000))}s`;
  };
  const total = $derived(
    (view?.lanes ?? []).reduce((n, l) => n + (l.models?.length ?? 0), 0) +
      (view?.split?.length ?? 0) +
      (view?.unpinned?.length ?? 0),
  );
</script>

<section class="panel gpu-settings">
  <details>
    <summary><strong>GPU headroom</strong> <span class="muted small">VRAM kept free on each card before a model loads</span></summary>
    <p class="muted small">Vision models add 512 MiB for the projector. A load that clearly won't fit is refused; a tight fit loads with a warning.</p>
    {#if preferenceError}<p class="err small">{preferenceError}</p>{/if}
    {#if preferenceMessage}<p class="ok small">{preferenceMessage}</p>{/if}
    <div class="gpu-preferences">
      {#each view?.gpuSettings ?? [] as setting (settingKey(setting))}
        {@const d = drafts[settingKey(setting)]}
        {#if d}
          <div class="gpu-preference">
            <div class="row between"><strong>{setting.gpu.name}</strong>{#if setting.gpu.integrated}<span class="tag amd">iGPU</span>{/if}</div>
            <label class="small">Headroom (MiB)
              <input class="num" type="number" min="256" max="65536" step="256" bind:value={d.headroomMiB} />
            </label>
            {#if setting.gpu.integrated}
              <label class="small"><input type="checkbox" bind:checked={d.allowIntegrated} /> allow this iGPU as a placement target</label>
            {/if}
            <button class="small" disabled={preferenceBusy} onclick={() => saveGPUPreference(setting)}>Save</button>
          </div>
        {/if}
      {:else}
        <span class="muted small">No GPUs detected yet.</span>
      {/each}
    </div>
  </details>
</section>

<section class="panel profiles-panel">
  <div class="row between">
    <div>
      <h2>Workload profiles</h2>
      <p class="muted small">Save which models should be loaded together. Switching always shows a preview first.</p>
    </div>
  </div>
  {#if profileError}<p class="err">{profileError}</p>{/if}
  {#if profileMessage}<p class="ok small">{profileMessage}</p>{/if}
  <div class="profile-create">
    <input bind:value={profileName} placeholder="Profile name" aria-label="New profile name" />
    <input bind:value={profileNote} placeholder="Optional note" aria-label="Profile note" />
    <button class="primary" disabled={profileBusy} onclick={createProfile}>Create from loaded</button>
  </div>
  {#if profiles.length}
    <div class="schedule-box">
      <div class="row between">
        <div>
          <h3>Schedule</h3>
          <p class="muted small">A profile stays active until the next scheduled time, including overnight.</p>
        </div>
        {#if scheduleStatus.nextChange}
          <span class="muted small">Next: {scheduleStatus.nextProfile} at {scheduleTimeLabel(scheduleStatus.nextChange)}</span>
        {/if}
      </div>
      {#if scheduleStatus.lastResult}<p class="ok small">{scheduleStatus.lastResult}</p>{/if}
      <div class="schedule-editor">
        <select bind:value={scheduleProfile} aria-label="Scheduled profile">
          {#each profiles as p (p.name)}<option value={p.name}>{p.name}</option>{/each}
        </select>
        <input type="time" bind:value={scheduleTime} aria-label="Schedule start time" />
        <div class="schedule-days" aria-label="Schedule weekdays">
          {#each dayNames as day, i}
            <label class="small"><input type="checkbox" checked={scheduleDays.includes(i)} onchange={(e) => toggleScheduleDay(i, e.currentTarget.checked)} /> {day}</label>
          {/each}
        </div>
        <label class="small"><input type="checkbox" bind:checked={scheduleEnabled} /> Enabled</label>
        <button class="primary" disabled={profileBusy} onclick={saveSchedule}>{editingSchedule < 0 ? 'Add schedule' : 'Save schedule'}</button>
        {#if editingSchedule >= 0}<button disabled={profileBusy} onclick={cancelScheduleEdit}>Cancel edit</button>{/if}
      </div>
      {#if schedules.length}
        <div class="schedules">
          {#each schedules as entry, i (i)}
            <div class="schedule-row">
              <span class:muted={!entry.enabled}><strong>{entry.profileName}</strong> · {(entry.days ?? []).map((d) => dayNames[d]).join(', ')} · {entry.startTime}{entry.enabled ? '' : ' · disabled'}</span>
              <div class="row"><button disabled={profileBusy} onclick={() => editSchedule(i)}>Edit</button><button class="remove" disabled={profileBusy} onclick={() => deleteSchedule(i)}>Remove</button></div>
            </div>
          {/each}
        </div>
      {:else}
        <p class="muted small">No schedule entries yet.</p>
      {/if}
    </div>
  {/if}
  {#if profiles.length}
    <div class="profiles">
      {#each profiles as p (p.name)}
        <div class="profile-card">
          <div class="row between">
            <strong>{p.name}</strong>
            <div class="row">
              <button disabled={profileBusy} onclick={() => previewProfile(p.name)}>Preview switch</button>
              <button class="remove" disabled={profileBusy} onclick={() => deleteProfile(p)}>Delete</button>
            </div>
          </div>
          {#if p.note}<p class="muted small">{p.note}</p>{/if}
          <div class="profile-models">
            {#each allModels as m (m.id)}
              <label class="small"><input type="checkbox" checked={selectedProfile(p).includes(m.id)} onchange={(e) => toggleProfileModel(p, m.id, e.currentTarget.checked)} /> {m.name || m.id}</label>
            {:else}
              <span class="muted small">No models in config.yaml.</span>
            {/each}
          </div>
          <button class="save-profile" disabled={profileBusy} onclick={() => saveEditedProfile(p)}>Save model list</button>
        </div>
      {/each}
    </div>
  {:else}
    <p class="muted small">No profiles yet. Create one from the models that are loaded now.</p>
  {/if}
</section>

{#if pendingProfile}
  {@const unload = pendingProfile.unload ?? []}
  {@const keep = pendingProfile.keep ?? []}
  {@const load = pendingProfile.load ?? []}
  {@const gpus = pendingProfile.gpus ?? []}
  {@const busyModels = pendingProfile.busy ?? []}
  {@const busyUnknown = pendingProfile.busyUnknown ?? []}
  {@const problems = pendingProfile.problems ?? []}
  <div class="backdrop" role="presentation">
    <div class="dialog profile-dialog" role="dialog" aria-modal="true" aria-labelledby="profile-preview-title">
      <h2 id="profile-preview-title">Switch to {pendingProfile.profile.name}</h2>
      {#if pendingProfile.profile.note}<p class="muted small">{pendingProfile.profile.note}</p>{/if}
      <div class="profile-columns">
        <div><strong>Unload</strong>{#if unload.length}<ul>{#each unload as id}<li>{id}</li>{/each}</ul>{:else}<p class="muted small">Nothing</p>{/if}</div>
        <div><strong>Keep</strong>{#if keep.length}<ul>{#each keep as id}<li>{id}</li>{/each}</ul>{:else}<p class="muted small">Nothing</p>{/if}</div>
        <div><strong>Load</strong>{#if load.length}<ul>{#each load as id}<li>{id}</li>{/each}</ul>{:else}<p class="muted small">Nothing</p>{/if}</div>
      </div>
      <div>
        <strong>VRAM after unloads</strong>
        {#if gpus.length}
          <ul class="profile-vram">
            {#each gpus as g}<li>GPU {g.gpu}: {gib(g.targetMiB)} GiB target ({gib(g.needMiB)} GiB to load), {gib(g.freeMiB)} GiB free now / {gib(g.availableMiB)} GiB after unloads {g.fits ? '— fits' : '— does not fit'}</li>{/each}
          </ul>
        {:else}<p class="muted small">No GPU estimate available.</p>{/if}
      </div>
      {#if problems.length}<ul class="warnings">{#each problems as problem}<li>{problem}</li>{/each}</ul>{/if}
      {#if busyModels.length || busyUnknown.length}
        <div class="busy-warning">
          {#if busyModels.length}<p><strong>Busy models will be cut off:</strong> {busyModels.map((b) => `${b.name || b.id} (${b.requests})`).join(', ')}</p>{/if}
          {#if busyUnknown.length}<p><strong>Couldn't check for active requests:</strong> {busyUnknown.join(', ')} (no /slots). Unloading would cut off any request in progress.</p>{/if}
          <label class="small"><input type="checkbox" bind:checked={confirmBusy} /> I understand any active requests on these models will stop.</label>
        </div>
      {/if}
      <div class="buttons">
        <button class="primary" disabled={profileBusy || problems.length > 0 || ((busyModels.length > 0 || busyUnknown.length > 0) && !confirmBusy)} onclick={switchProfile}>Switch</button>
        <button disabled={profileBusy} onclick={() => (pendingProfile = null)}>Cancel</button>
      </div>
    </div>
  </div>
{/if}

{#snippet card(m: Model, laneGPU: GPU | null)}
  <div
    class="card"
    class:on={loaded(m)}
    class:draggable={movable(m)}
    class:dragging={dragging?.id === m.id}
    class:moving={moving === m.id}
    draggable={movable(m) && moving === null}
    ondragstart={(e) => onDragStart(e, m)}
    ondragend={() => { dragging = null; dropTarget = null; }}
    role="listitem"
    title={movable(m) ? 'Drag onto another GPU to move it' : ''}
  >
    <div class="row between">
      <strong title={m.id}>{#if movable(m)}<span class="grip" aria-hidden="true">⠿</span>{/if}{m.name || m.id}</strong>
      <span class="state {m.state || 'stopped'}">{moving === m.id ? 'moving…' : stateLabel(m)}</span>
    </div>
    <div class="muted small meta">
      {#if m.name}<span>{m.id}</span>{/if}
      {#if m.backend}<span>{m.backend}</span>{/if}
      {#if m.cmd.devices?.length}<span><code>{m.cmd.devices.join(',')}</code></span>{/if}
      {#if m.fileMiB}
        <span class:warn={laneGPU && m.fileMiB > laneGPU.totalMiB}>
          {gib(m.fileMiB)} GiB file{laneGPU && m.fileMiB > laneGPU.totalMiB ? ' (bigger than this GPU)' : ''}
        </span>
      {/if}
    </div>
    {#if m.state === 'ready' && m.measuredMiB > 0}
      <p class="small calibration" class:warn={calibrationDelta(m) > 0.1}>
        Uses {gib(m.measuredMiB)} GiB (estimate was {gib(m.estimatedMiB)})
      </p>
    {/if}
    {#if m.state === 'starting'}
      {@const current = loadStageIndex(m)}
      <div class="load-progress" role="status" aria-label={`${loadStageLabel(m)} ${elapsed(m)} elapsed`}>
        <div class="row between load-progress-text">
          <span>{loadStageLabel(m)}</span>
          <span class="muted">{elapsed(m)}</span>
        </div>
        <div class="load-steps" aria-hidden="true">
          {#each loadStages as _, i}<span class:done={i < current} class:current={i === current}></span>{/each}
        </div>
      </div>
    {/if}
    {#each m.notes ?? [] as n}<p class="note">{n}</p>{/each}
    {#each m.deviceWarnings ?? [] as warning}
      <div class="device-warning" role="alert">
        <p>{warning.message}</p>
        <button class="primary" disabled={moving !== null} onclick={() => fixDevice(m)}>Fix</button>
      </div>
    {/each}
    {#if diagOf(m.id)}
      {@const d = diagOf(m.id)!}
      <div class="diag" role="alert">
        <p class="diag-title">{d.title}</p>
        <ul>
          {#each d.advice ?? [] as a}<li>{a}</li>{/each}
        </ul>
        {#if d.evidence?.length}
          <details>
            <summary>Evidence</summary>
            {#each d.evidence as line}<pre>{line}</pre>{/each}
          </details>
        {/if}
        <button class="link" onclick={() => onOpenLogs?.(m.id)}>Show in Logs</button>
      </div>
    {:else if view?.loadErrors?.[m.id]}
      <p class="err small">Load failed: {view.loadErrors[m.id]} <span class="muted">(working out why…)</span></p>
    {/if}
    <div class="row">
      {#if view?.running}
        {#if loaded(m) || m.state === 'stopping'}
          <button disabled={busy[m.id] || m.state === 'stopping'} onclick={() => act(m, LanesService.Unload)}>Unload</button>
        {:else}
          <button disabled={busy[m.id]} onclick={() => act(m, LanesService.Load)}>Load</button>
        {/if}
      {/if}
      {#if movable(m)}
        <button onclick={() => (tuningModelID = m.id)}>Tune settings</button>
        <select
          class="move"
          aria-label="Move {m.id} to another GPU"
          disabled={moving !== null}
          value=""
          onchange={(e) => { const v = e.currentTarget.value; e.currentTarget.value = ''; if (v !== '') move(m, +v); }}
        >
          <option value="" disabled>Move to…</option>
          {#each view?.lanes ?? [] as l (l.gpu.luid)}
            {#if laneOf(m) !== l.gpu.index}<option value={l.gpu.index}>{l.gpu.name}</option>{/if}
          {/each}
        </select>
      {/if}
      <button
        class="remove"
        class:pushed={!movable(m)}
        disabled={moving !== null || removing !== null}
        aria-label="Remove {m.id} from the config"
        title="Remove from llama-swap's config"
        onclick={() => (confirmRemove = confirmRemove === m.id ? null : m.id)}
      >{removing === m.id ? 'Removing…' : 'Remove'}</button>
    </div>
    {#if confirmRemove === m.id}
      <div class="confirm" role="alertdialog" aria-label="Confirm removing {m.id}">
        <p class="small">
          Remove <strong>{m.name || m.id}</strong> from llama-swap's config?{loaded(m) ? ' It will be unloaded.' : ''}
          The model file stays on disk, and Config → History can undo this.
        </p>
        <div class="row">
          <button class="danger" onclick={() => remove(m)}>Remove</button>
          <button onclick={() => (confirmRemove = null)}>Cancel</button>
        </div>
      </div>
    {/if}
  </div>
{/snippet}

<section class="panel">
  <div class="row between">
    <h2>GPU lanes</h2>
    {#if view && !view.running}
      <span class="muted small">llama-swap isn't running: states are unknown and Load is off</span>
    {/if}
  </div>
  {#if view?.error}<p class="err">{view.error}</p>{/if}
  {#if actionError}<p class="err">{actionError}</p>{/if}
  {#if moveNote}<p class="ok small">{moveNote}</p>{/if}

  {#if pendingPreview}
    <ConfigDiff
      original={pendingPreview.preview.current}
      modified={pendingPreview.preview.text}
      title={pendingPreview.kind === 'move' ? 'Review moved model' : pendingPreview.kind === 'fix' ? 'Review GPU device fix' : 'Review removed model'}
      notes={pendingPreview.preview.notes ?? []}
      warnings={pendingPreview.preview.warnings ?? []}
      busy={savingPreview}
      onDecision={(save) => (save ? savePreview() : cancelPreview())}
    />
  {/if}

  {#if firstLoad}
    <p class="muted">Reading config and asking each llama-server build for its devices…</p>
  {:else if view}
    <div class="lanes" style="--n:{Math.max(1, view.lanes?.length ?? 1)}">
      {#each view.lanes ?? [] as l (l.gpu.luid)}
        {@const s = samples[l.gpu.index]}
        {@const otherMiB = (l.others ?? []).reduce((n, o) => n + o.usedMiB, 0)}
        <div
          class="lane"
          class:drop={dropTarget === l.gpu.index}
          class:can-drop={dragging !== null && dragging.from !== l.gpu.index}
          role="list"
          aria-label="Models on {l.gpu.name}"
          ondragover={(e) => onDragOver(e, l.gpu.index)}
          ondragleave={() => { if (dropTarget === l.gpu.index) dropTarget = null; }}
          ondrop={(e) => onDrop(e, l.gpu.index)}
        >
          <div class="lane-head">
            <div class="row between">
              <strong>{l.gpu.name}</strong>
              <VendorTag vendor={l.gpu.vendor} integrated={l.gpu.integrated} />
            </div>
            <div class="bar" role="meter" aria-valuenow={pct(l.gpu)} aria-valuemin="0" aria-valuemax="100" aria-label="VRAM used">
              <div class="fill" style="width:{pct(l.gpu)}%"></div>
            </div>
            <div class="muted small">
              {s ? gib(s.freeMiB) : '–'} GiB free of {gib(l.gpu.totalMiB)}
              {#if l.devices?.length}
                · {#each l.devices as d, i}{i ? ', ' : ''}<code title={d.description}>{d.name}</code>{#if !d.sure}<span class="warn" title="Matched by order: identical cards">?</span>{/if}{/each}
              {/if}
            </div>
            {#if s && (s.tempAvailable || s.powerAvailable || s.clocksAvailable || s.utilAvailable)}
              <GpuTelemetry sample={s} name={l.gpu.name} />
            {/if}
            {#if l.otherWarn}
              <p class="warn small capacity-warning">
                Other apps are using {gib(otherMiB)} GiB on this card: only {gib(l.realFreeMiB)} GiB is really free for models, but the pool lets llama-swap plan {gib(l.poolMiB)} GiB. Loads may fail or spill into system RAM.
              </p>
            {/if}
            {#if l.others?.length}
              <ul class="others" aria-label="VRAM used outside llama-swap">
                {#each l.others as o}
                  <li class:app={o.model || o.app !== 'Other apps'} title={`${o.detail ? o.detail + ' · ' : ''}PID ${(o.pids ?? []).join(', ')}`}>
                    <span class="who">
                      {o.app}{#if o.model}{' '}<span class="muted">· {o.model}</span>{/if}
                    </span>
                    <span class="mib">{gib(o.usedMiB)} GiB</span>
                  </li>
                {/each}
              </ul>
            {/if}
          </div>
          {#each l.models ?? [] as m (m.id)}
            {@render card(m, l.gpu)}
          {:else}
            <p class="muted small empty">No models pinned here.</p>
          {/each}
          <button class="add" onclick={() => onAddModel?.(l.gpu.index)}>+ Add model</button>
        </div>
      {/each}
    </div>

    {#if view.split?.length}
      <!-- Same box as a GPU lane, under all of them, so a split model reads as
           sitting across the lanes rather than as a loose list. -->
      <div class="lane split-lane">
        <div class="lane-head">
          <div class="row between">
            <strong>Split across GPUs</strong>
            <span class="row">
              {#each splitGPUs as g (g.luid)}<VendorTag vendor={g.vendor} integrated={g.integrated} />{/each}
            </span>
          </div>
          <p class="muted small">Each uses every GPU it lists, so loading one can unload the models in those lanes (depending on your groups).</p>
        </div>
        <div class="split-list" role="list" aria-label="Models split across GPUs">
          {#each view.split as m (m.id)}
            <!-- role="none": the card inside is the list item. -->
            <div class="split" role="none">
              <div class="muted small">
                {(m.gpus ?? []).map((g) => gpuByIndex[g]?.name ?? `GPU ${g}`).join(' + ')}
                {#if m.cmd.splitMode}· <code>-sm {m.cmd.splitMode}</code>{/if}
                {#if m.cmd.tensorSplit}· <code>-ts {m.cmd.tensorSplit}</code>{/if}
              </div>
              {@render card(m, null)}
            </div>
          {/each}
        </div>
      </div>
    {/if}

    {#if view.unpinned?.length}
      <h3>Not pinned to a GPU</h3>
      <div class="list">
        {#each view.unpinned as m (m.id)}{@render card(m, null)}{/each}
      </div>
    {/if}

    {#if total === 0 && !view.error}
      <p class="muted">
        No models in llama-swap yet. Use <strong>+ Add model</strong> on a GPU, the Models tab, or edit
        <button class="link" onclick={() => onOpenConfig?.()}>config.yaml</button> by hand.
      </p>
    {/if}
  {/if}
</section>

{#if tuningModelID}
  <TuneSettings modelID={tuningModelID} onClose={() => (tuningModelID = null)} onSaved={refresh} />
{/if}

<style>
  .panel { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 16px; display: grid; gap: 12px; }
  h2 { font-size: 16px; }
  h3 { font-size: 14px; margin-top: 8px; }
  .row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .row button { white-space: nowrap; }
  .row select.move { flex: 1 1 120px; min-width: 0; }
  .between { justify-content: space-between; }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  .err { color: var(--err); margin: 0; }
  .diag { border: 1px solid color-mix(in srgb, var(--err) 45%, transparent); background: color-mix(in srgb, var(--err) 7%, transparent); border-radius: 8px; padding: 8px 10px; display: grid; gap: 4px; font-size: 12px; }
  .diag-title { margin: 0; font-weight: 600; color: var(--err); font-size: 13px; }
  .diag ul { margin: 0; padding-left: 18px; }
  .diag details summary { cursor: pointer; color: var(--muted); }
  .diag pre { margin: 4px 0 0; padding: 4px 6px; background: var(--code-bg); border-radius: 4px; white-space: pre-wrap; word-break: break-all; font-size: 11px; }
  .diag .link { justify-self: start; }
  .warn { color: var(--warn); }
  code { font-size: 12px; }
  p { margin: 0; }

  .lanes { display: grid; grid-template-columns: repeat(var(--n), minmax(240px, 1fr)); gap: 12px; overflow-x: auto; }
  /* minmax(0, 1fr): the column fits the lane instead of growing to the widest
     unbreakable content (a long model name), which pushed everything past the edge. */
  .lane { min-width: 0; grid-template-columns: minmax(0, 1fr); border: 1px solid var(--border); border-radius: 8px; padding: 10px; display: grid; gap: 8px; align-content: start; background: var(--bg); }
  .lane-head { display: grid; gap: 6px; padding-bottom: 4px; min-width: 0; }
  .capacity-warning { overflow-wrap: anywhere; }
  .empty { padding: 12px 0; text-align: center; }
  .others { list-style: none; margin: 0; padding: 0; display: grid; gap: 2px; font-size: 12px; color: var(--muted); }
  .others li { display: flex; justify-content: space-between; gap: 8px; }
  .others li.app { color: var(--warn); }
  .others .who { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; flex: 1 1 auto; }
  .others .mib { white-space: nowrap; font-variant-numeric: tabular-nums; }

  .tag { font-size: 11px; padding: 2px 8px; border-radius: 999px; border: 1px solid currentColor; text-transform: uppercase; white-space: nowrap; }
  .tag.amd { color: var(--amd); }
  .tag.nvidia { color: var(--nvidia); }
  .bar { height: 8px; border-radius: 4px; background: var(--code-bg); overflow: hidden; }
  .fill { height: 100%; background: var(--accent); transition: width 0.4s; }

  .card { border: 1px solid var(--border); border-radius: 8px; padding: 10px; background: var(--panel); display: grid; grid-template-columns: minmax(0, 1fr); gap: 6px; min-width: 0; }
  .card.draggable { cursor: grab; }
  .card.dragging { opacity: 0.4; }
  .card.moving { opacity: 0.6; pointer-events: none; }
  .grip { color: var(--muted); margin-right: 6px; font-weight: 400; }
  .lane.can-drop { outline: 2px dashed var(--border); outline-offset: -2px; }
  .lane.drop { outline: 2px dashed var(--accent); outline-offset: -2px; background: var(--panel); }
  button.remove { color: var(--muted); }
  button.remove.pushed { margin-left: auto; }
  button.danger { color: var(--err); border-color: var(--err); }
  .confirm { border: 1px solid var(--err); border-radius: 6px; padding: 8px; display: grid; gap: 6px; }
  .confirm strong { white-space: normal; }
  select.move { min-width: 0; max-width: 60%; padding: 3px 6px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); color: var(--muted); font-size: 12px; margin-left: auto; }
  .ok { color: var(--ok); margin: 0; }
  .card.on { border-color: var(--ok); }
  .card strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }
  .meta { display: flex; flex-wrap: wrap; gap: 4px 10px; }
  .note { font-size: 12px; color: var(--warn); }
  .device-warning { border: 1px solid var(--warn); border-radius: 6px; padding: 8px; display: flex; align-items: center; justify-content: space-between; gap: 8px; color: var(--warn); font-size: 12px; }
  .device-warning p { margin: 0; overflow-wrap: anywhere; }
  .state { font-size: 11px; padding: 1px 8px; border-radius: 999px; border: 1px solid var(--border); color: var(--muted); white-space: nowrap; }
  .state.ready { color: var(--ok); border-color: var(--ok); }
  .state.starting, .state.stopping { color: var(--warn); border-color: var(--warn); }
  .load-progress { display: grid; gap: 5px; color: var(--accent); font-size: 12px; }
  .load-progress-text { font-variant-numeric: tabular-nums; }
  .load-steps { display: grid; grid-template-columns: repeat(5, 1fr); gap: 4px; }
  .load-steps span { height: 4px; border-radius: 3px; background: var(--border); }
  .load-steps span.done { background: var(--muted); }
  .load-steps span.current { background: var(--accent); }

  .list { display: grid; grid-template-columns: repeat(auto-fill, minmax(300px, 1fr)); gap: 12px; }
  .split { display: grid; gap: 4px; }
  .split-lane { margin-top: 12px; }
  /* One full-width card per split model: it spans the lanes above it. */
  .split-list { display: grid; grid-template-columns: minmax(0, 1fr); gap: 8px; }
  /* Keep "Move to…" the size it is in a lane instead of stretching across. */
  .split-list .row select.move { flex: 0 1 200px; }
  button { padding: 4px 12px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); cursor: pointer; }
  button:disabled { opacity: 0.5; cursor: default; }
  button.add { border-style: dashed; color: var(--muted); background: none; padding: 8px; }
  button.add:hover { color: var(--accent); border-color: var(--accent); }
  button.link { border: none; background: none; padding: 0; color: var(--accent); text-decoration: underline; }

  .profiles-panel { margin-bottom: 0; }
  .gpu-settings { margin-bottom: 0; }
  .gpu-preferences { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 10px; }
  .gpu-preference { border: 1px solid var(--border); border-radius: 8px; padding: 10px; display: grid; gap: 7px; }
  .gpu-preference label { display: flex; align-items: center; gap: 6px; justify-content: space-between; }
  .gpu-preference input.num { width: 100px; padding: 4px 6px; border: 1px solid var(--border); border-radius: 5px; background: var(--bg); color: var(--text); }
  .profile-create { display: flex; gap: 8px; flex-wrap: wrap; }
  .profile-create input { min-width: 180px; flex: 1 1 180px; padding: 5px 8px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); }
  button.primary { background: var(--accent); border-color: var(--accent); color: #fff; }
  .profiles { display: grid; grid-template-columns: repeat(auto-fill, minmax(300px, 1fr)); gap: 10px; }
  .profile-card { border: 1px solid var(--border); border-radius: 8px; padding: 10px; display: grid; gap: 8px; }
  .profile-models { display: grid; gap: 4px; max-height: 150px; overflow: auto; }
  .profile-models label { overflow-wrap: anywhere; }
  .save-profile { justify-self: start; }
  .schedule-box { border-top: 1px solid var(--border); padding-top: 12px; display: grid; gap: 8px; }
  .schedule-editor { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
  .schedule-editor select, .schedule-editor input[type="time"] { padding: 5px 8px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); }
  .schedule-days { display: flex; gap: 6px; flex-wrap: wrap; }
  .schedule-days label { white-space: nowrap; }
  .schedules { display: grid; gap: 5px; }
  .schedule-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; border: 1px solid var(--border); border-radius: 6px; padding: 6px 8px; }
  .schedule-row > span { min-width: 0; overflow-wrap: anywhere; }
  .backdrop { position: fixed; inset: 0; background: rgb(0 0 0 / 0.35); display: grid; place-items: center; z-index: 70; padding: 16px; }
  .dialog { background: var(--panel); color: var(--text); border: 1px solid var(--border); border-radius: 10px; padding: 18px 20px; max-width: 680px; width: 100%; display: grid; gap: 12px; box-shadow: 0 10px 30px rgb(0 0 0 / 0.25); }
  .dialog h2 { margin: 0; font-size: 16px; }
  .dialog p { margin: 0; }
  .profile-columns { display: grid; grid-template-columns: repeat(3, 1fr); gap: 10px; }
  .profile-columns > div { min-width: 0; border: 1px solid var(--border); border-radius: 6px; padding: 8px; }
  .profile-columns ul, .profile-vram { margin: 5px 0 0; padding-left: 18px; font-size: 12px; overflow-wrap: anywhere; }
  .warnings { margin: 0; padding-left: 18px; color: var(--warn); font-size: 12px; }
  .busy-warning { border: 1px solid var(--warn); border-radius: 6px; padding: 8px; display: grid; gap: 5px; color: var(--warn); }
  .buttons { display: flex; gap: 8px; justify-content: flex-end; }
  @media (max-width: 620px) { .profile-columns { grid-template-columns: 1fr; } }
</style>
