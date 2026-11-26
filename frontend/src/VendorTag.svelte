<script lang="ts">
  // The GPU vendor pill used on every GPU card (Lanes, Performance), so the
  // pages look the same.
  let { vendor, integrated = false }: { vendor: string; integrated?: boolean } = $props();
</script>

<span class="vendor-tag {vendor}">{vendor}{integrated ? ' · iGPU' : ''}</span>

<style>
  .vendor-tag { font-size: 11px; padding: 2px 8px; border-radius: 999px; border: 1px solid currentColor; text-transform: uppercase; white-space: nowrap; color: var(--muted); }
  .vendor-tag.amd { color: var(--amd); }
  .vendor-tag.nvidia { color: var(--nvidia); }
  .vendor-tag.intel { color: var(--intel); }
</style>
