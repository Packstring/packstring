<script lang="ts">
  // The GPU vendor pill used on every GPU card (Lanes, Performance), so the
  // pages look the same.
  let { vendor, integrated = false }: { vendor: string; integrated?: boolean } = $props();
</script>

<span class="vendor-tag {vendor}">{vendor}{integrated ? ' · iGPU' : ''}</span>

<style>
  .vendor-tag { font-size: var(--fs-xs); line-height: 16px; padding: 1px var(--sp-2); border-radius: var(--r-pill); text-transform: uppercase; letter-spacing: 0.03em; white-space: nowrap; color: var(--muted); background: var(--surface-2); }
  .vendor-tag.amd { color: var(--amd); background: color-mix(in srgb, var(--amd) 12%, transparent); }
  .vendor-tag.nvidia { color: var(--nvidia); background: color-mix(in srgb, var(--nvidia) 14%, transparent); }
  .vendor-tag.intel { color: var(--intel); background: color-mix(in srgb, var(--intel) 12%, transparent); }
</style>
