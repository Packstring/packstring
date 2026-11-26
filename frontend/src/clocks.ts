// Below this a clock is treated as gated: the GPU has switched it (almost)
// off while idle and the driver reports an average close to zero. RDNA3 cards
// read 0-30 MHz core and memory at idle; NVIDIA's lowest idle state is ~200 MHz.
export const gatedBelowMHz = 100;

export function isGated(mhz: number): boolean {
  // 0 is a real gated reading; null or a negative error value is not.
  return typeof mhz === 'number' && mhz >= 0 && mhz < gatedBelowMHz;
}

// "2750 / 2487 MHz", "13 / 10 MHz · gated", "2750 / 14 MHz · memory gated".
export function clockText(gpuMHz: number, memoryMHz: number): string {
  const text = `${gpuMHz} / ${memoryMHz} MHz`;
  const core = isGated(gpuMHz);
  const memory = isGated(memoryMHz);
  if (core && memory) return `${text} · gated`;
  if (core) return `${text} · core gated`;
  if (memory) return `${text} · memory gated`;
  return text;
}

export const gatedTitle = `Gated: under ${gatedBelowMHz} MHz, the GPU has switched the clock (almost) off while idle.`;
