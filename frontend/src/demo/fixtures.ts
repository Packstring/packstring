// Demo-mode data: a made-up PC with two GPUs and a few public models, used by
// `npm run demo` to show the UI in a browser without the Go backend. Nothing
// here may name a real person, machine, LAN address or key, because these
// pages are what README screenshots are taken from.
import type * as M from '../../bindings/github.com/packstring/packstring/models';
import type * as G from '../../bindings/github.com/packstring/packstring/internal/gpu/models';
import type * as L from '../../bindings/github.com/packstring/packstring/internal/lanes/models';
import type * as LS from '../../bindings/github.com/packstring/packstring/internal/logstore/models';
import type * as HF from '../../bindings/github.com/packstring/packstring/internal/hf/models';
import { State } from '../../bindings/github.com/packstring/packstring/internal/supervisor/models';

const now = Date.now();
const ago = (s: number) => new Date(now - s * 1000).toISOString();
const MODELS = 'D:\\Models';

export const gpus: G.GPU[] = [
  { index: 0, name: 'AMD Radeon RX 7900 XTX', vendor: 'amd', luid: '0-1', uuid: '', pci: '0000:03:00.0', pciBus: 3, totalMiB: 24560, integrated: false },
  { index: 1, name: 'NVIDIA GeForce RTX 4070 Ti SUPER', vendor: 'nvidia', luid: '0-2', uuid: '', pci: '0000:0b:00.0', pciBus: 11, totalMiB: 16376, integrated: false },
  { index: 2, name: 'AMD Radeon(TM) Graphics', vendor: 'amd', luid: '0-3', uuid: '', pci: '0000:10:00.0', pciBus: 16, totalMiB: 512, integrated: true },
];

function telemetry(base: number, power: number) {
  return Array.from({ length: 60 }, (_, i) => ({
    at: ago(120 - i * 2), tempC: base + Math.round(4 * Math.sin(i / 6)), hotspotC: base + 14, powerW: power + Math.round(30 * Math.sin(i / 5)),
    gpuClockMHz: 2400 + 60 * Math.sin(i / 4), memoryClockMHz: 2500, utilPct: 45 + Math.round(35 * Math.sin(i / 5)), utilAvailable: true,
  }));
}

export const samples = (): G.Sample[] => [
  { index: 0, usedMiB: 19870, freeMiB: 4690, memoryAvailable: true, utilPct: 72, utilAvailable: true, tempC: 61, hotspotC: 78, tempAvailable: true, powerW: 284, powerAvailable: true, gpuClockMHz: 2465, memoryClockMHz: 2500, clocksAvailable: true, history: telemetry(58, 260), throttling: false },
  { index: 1, usedMiB: 11240, freeMiB: 5136, memoryAvailable: true, utilPct: 38, utilAvailable: true, tempC: 54, hotspotC: 66, tempAvailable: true, powerW: 171, powerAvailable: true, gpuClockMHz: 2610, memoryClockMHz: 1313, clocksAvailable: true, history: telemetry(52, 160), throttling: false },
  { index: 2, usedMiB: 210, freeMiB: 302, memoryAvailable: true, utilPct: 3, utilAvailable: true, tempC: 44, hotspotC: 0, tempAvailable: true, powerW: 0, powerAvailable: false, gpuClockMHz: 0, memoryClockMHz: 0, clocksAvailable: false, throttling: false },
];

const cmd = (model: string, dev: string, ctx: number, extra: Partial<L.Cmd> = {}): L.Cmd => ({
  binary: 'C:\\Packstring\\builds\\b6123-vulkan\\llama-server.exe', args: [], model: `${MODELS}\\${model}`, devices: [dev], splitMode: '', tensorSplit: '', mainGPU: 0, overrideTensor: [],
  ctx, batch: 2048, ubatch: 512, kv: 'q8_0', kvV: 'q8_0', flashAttn: 'on', gpuLayers: 999, cpuMoe: 0, threads: 0, cacheRam: 0, parallel: 2,
  temp: 0.7, topP: 0.8, repeatPenalty: 1, mmproj: '', chatTemplate: '', chatTemplateFile: '', jinja: false, llamaServer: true, ...extra,
});

const model = (id: string, name: string, file: string, dev: string, gpu: number, state: string, fileMiB: number, est: number, ctx: number, line: number, extra: Partial<L.Model> = {}): L.Model => ({
  id, name, cmd: cmd(file, dev, ctx), backend: 'Vulkan', gpus: [gpu], state, fileMiB, notes: null, deviceWarnings: null, line,
  loadStage: state === 'ready' ? 'ready' : '', loadStageStartedAt: ago(30), loadStartedAt: ago(40), estimatedMiB: est, measuredMiB: state === 'ready' ? est - 180 : 0, ...extra,
});

export const lanes = (): M.LanesView => ({
  running: true,
  error: '',
  loadErrors: {},
  diagnoses: {},
  lanes: [
    {
      gpu: gpus[0], devices: [{ name: 'Vulkan0', backend: 'Vulkan', description: gpus[0].name, totalMiB: 24560, freeMiB: 4690, gpu: 0, sure: true }],
      poolMiB: 24560, plannedMiB: 21100, realFreeMiB: 4690, otherWarn: false, others: [],
      models: [
        model('qwen3-30b-a3b', 'Qwen3 30B A3B', 'Qwen3-30B-A3B-Q4_K_M.gguf', 'Vulkan0', 0, 'ready', 17700, 19900, 32768, 4),
        model('qwen3-embed-0.6b', 'Qwen3 Embedding 0.6B', 'Qwen3-Embedding-0.6B-Q8_0.gguf', 'Vulkan0', 0, 'stopped', 610, 1200, 8192, 18),
      ],
    },
    {
      gpu: gpus[1], devices: [{ name: 'Vulkan1', backend: 'Vulkan', description: gpus[1].name, totalMiB: 16376, freeMiB: 5136, gpu: 1, sure: true }],
      poolMiB: 16376, plannedMiB: 11900, realFreeMiB: 5136, otherWarn: false,
      others: [{ app: 'Desktop', model: '', detail: 'Windows desktop and browser', pids: null, usedMiB: 860 }],
      models: [
        model('gemma-3-12b', 'Gemma 3 12B', 'gemma-3-12b-it-Q4_K_M.gguf', 'Vulkan1', 1, 'starting', 7300, 10400, 16384, 30, { loadStage: 'loading-weights' }),
        model('devstral-small', 'Devstral Small 24B', 'Devstral-Small-2507-Q4_K_M.gguf', 'Vulkan1', 1, 'stopped', 13600, 15900, 32768, 44),
      ],
    },
  ],
  split: [
    model('llama-3.3-70b', 'Llama 3.3 70B', 'Llama-3.3-70B-Instruct-Q3_K_M.gguf', 'Vulkan0', 0, 'stopped', 32400, 36800, 8192, 58, { gpus: [0, 1], cmd: cmd('Llama-3.3-70B-Instruct-Q3_K_M.gguf', 'Vulkan0', 8192, { devices: ['Vulkan0', 'Vulkan1'], tensorSplit: '60,40' }) }),
  ],
  unpinned: [],
  gpuSettings: gpus.map((gpu) => ({ gpu, identity: { name: gpu.name, pci: gpu.pci }, headroomMiB: gpu.integrated ? 256 : 1024, allowIntegrated: false })),
});

const win = (gen: number, pp: number, req: number): M.PerfWindow => ({
  requests: req, requestsPerMinute: req / 1, promptAverageTokensPerSecond: pp, promptP50TokensPerSecond: pp * 0.97, promptP95TokensPerSecond: pp * 1.2,
  generationAverageTokensPerSecond: gen, generationP50TokensPerSecond: gen * 1.01, generationP95TokensPerSecond: gen * 1.1, promptProcessingAverageMs: 310, running: 1,
});
const series = (gen: number, pp: number) => Array.from({ length: 40 }, (_, i) => ({ at: ago(600 - i * 15), generationTokensPerSecond: gen + 8 * Math.sin(i / 3), promptTokensPerSecond: pp + 120 * Math.cos(i / 4) }));

export const perf = (): M.PerfView => ({
  now: new Date().toISOString(), error: '',
  models: [
    {
      id: 'qwen3-30b-a3b', name: 'Qwen3 30B A3B', state: 'ready', busySlots: 1, totalSlots: 2, slotsKnown: true,
      lastRequest: { slot: 0, task: 412, promptTokens: 1840, promptMs: 1290, promptTokensPerSecond: 1426, generatedTokens: 612, generationMs: 6300, generationTokensPerSecond: 97.1, promptProcessingMs: 1290, arrivedAt: ago(12) },
      oneMinute: win(96.4, 1390, 4), fifteenMinutes: win(94.8, 1350, 37), series: series(95, 1380),
      live: [{ slot: 1, task: 413, generated: 188, tokensPerSecond: 98.2, averageTokensPerSecond: 96.9 }],
    },
    {
      id: 'gemma-3-12b', name: 'Gemma 3 12B', state: 'starting', busySlots: 0, totalSlots: 2, slotsKnown: true,
      lastRequest: { slot: 0, task: 77, promptTokens: 920, promptMs: 880, promptTokensPerSecond: 1045, generatedTokens: 301, generationMs: 6950, generationTokensPerSecond: 43.3, promptProcessingMs: 880, arrivedAt: ago(1300) },
      oneMinute: win(0, 0, 0), fifteenMinutes: win(43.1, 1010, 6), series: series(43, 1000), live: [],
    },
  ],
});

const host = (id: string, label: string, local: boolean, url: string, count: number): M.CatalogHost => ({ id, label, local, state: 'online', fetchedAt: ago(5), inferenceBaseUrl: url, modelCount: count, source: local ? 'packstring-local' : 'packstring-agent' });
export const catalog = (): M.Catalog => {
  const local = host('local', 'This PC', true, 'http://localhost:8080/v1', 5);
  const lab = host('workstation', 'Workstation', false, 'http://workstation.local:8080/v1', 2);
  const cm = (h: M.CatalogHost, id: string, name: string, status: string, backend: string, gpu: string[]): M.CatalogModel => ({ hostId: h.id, hostLabel: h.label, local: h.local, id, name, aliases: null, status, available: true, backend, gpus: gpu, inferenceBaseUrl: h.inferenceBaseUrl, source: h.source });
  return {
    fetchedAt: ago(5), hosts: [local, lab],
    models: [
      cm(local, 'qwen3-30b-a3b', 'Qwen3 30B A3B', 'ready', 'Vulkan', ['RX 7900 XTX']),
      cm(local, 'gemma-3-12b', 'Gemma 3 12B', 'starting', 'Vulkan', ['RTX 4070 Ti SUPER']),
      cm(local, 'devstral-small', 'Devstral Small 24B', 'stopped', 'Vulkan', ['RTX 4070 Ti SUPER']),
      cm(local, 'llama-3.3-70b', 'Llama 3.3 70B', 'stopped', 'Vulkan', ['RX 7900 XTX', 'RTX 4070 Ti SUPER']),
      cm(local, 'qwen3-embed-0.6b', 'Qwen3 Embedding 0.6B', 'stopped', 'Vulkan', ['RX 7900 XTX']),
      cm(lab, 'gpt-oss-20b', 'gpt-oss 20B', 'ready', 'CUDA', ['RTX 3060']),
      cm(lab, 'phi-4-mini', 'Phi-4 mini', 'stopped', 'CUDA', ['RTX 3060']),
    ],
  };
};

export const supervisor = (): M.SupervisorInfo => ({
  state: State.Running, pid: 4120, url: 'http://localhost:8080', error: '', exitCode: 0, startedAt: ago(5400),
  binary: 'C:\\Packstring\\llama-swap\\llama-swap.exe', version: 'v171', versionWarning: '', config: 'C:\\Packstring\\config.yaml', serviceInstalled: false,
  servicePackstringVersion: '', serviceUpdateAvailable: false,
});

// Free VRAM now and the card's total, so a model can fit now, fit once llama-swap
// unloads others, or be too large for the card.
const fit = (gpu: number, free: number, need: number): M.GPUFit => ({
  gpu, needMiB: need, availableMiB: free, headroomMiB: 1024, marginMiB: free - 1024 - need, source: 'estimated',
  status: need + 1024 <= free ? 'fits' : need <= free ? 'tight' : need <= (gpus[gpu]?.totalMiB ?? 0) - 600 ? 'fits-when-free' : 'wont-fit',
});
const lib = (file: string, name: string, arch: string, params: string, quant: string, fileMiB: number, need: number, inConfig: string[] | null, experts = 0): M.LibraryModel => ({
  path: `${MODELS}\\${file}`, name, folder: MODELS, root: MODELS, fileMiB, mmproj: '', arch, params, quant, maxCtx: 131072, needMiB: need,
  fits: [fit(0, 9000, need), fit(1, 15800, need)], overall: need <= 15800 ? 'fits' : need <= 23900 ? 'fits-when-free' : 'split', inConfig, layers: 48, experts,
});
export const library = (): M.LibraryView => ({
  defaultCtx: 16384, gpus, hidden: [],
  dirs: [{ path: MODELS, source: 'added', exists: true }],
  models: [
    lib('Qwen3-30B-A3B-Q4_K_M.gguf', 'Qwen3 30B A3B', 'qwen3moe', '30.5B', 'Q4_K_M', 17700, 19900, ['qwen3-30b-a3b'], 128),
    lib('gemma-3-12b-it-Q4_K_M.gguf', 'Gemma 3 12B', 'gemma3', '11.8B', 'Q4_K_M', 7300, 10400, ['gemma-3-12b']),
    lib('Devstral-Small-2507-Q4_K_M.gguf', 'Devstral Small 24B', 'llama', '23.6B', 'Q4_K_M', 13600, 15900, ['devstral-small']),
    lib('Llama-3.3-70B-Instruct-Q3_K_M.gguf', 'Llama 3.3 70B', 'llama', '70.6B', 'Q3_K_M', 32400, 36800, ['llama-3.3-70b']),
    lib('Qwen3-Embedding-0.6B-Q8_0.gguf', 'Qwen3 Embedding 0.6B', 'qwen3', '0.6B', 'Q8_0', 610, 1200, ['qwen3-embed-0.6b']),
    lib('Mistral-Small-3.2-24B-Q5_K_M.gguf', 'Mistral Small 3.2 24B', 'llama', '23.6B', 'Q5_K_M', 16300, 18900, null),
  ],
});

export const backends = (): M.BackendView[] => [
  { path: 'C:\\Packstring\\builds\\b6123-vulkan\\llama-server.exe', label: 'b6123 Vulkan', framework: 'Vulkan', version: 'b6123', source: 'downloaded', env: null, sizeBytes: 48_200_000, benchPath: '', checked: true, devices: null, gpus: [0, 1], error: '', flagsChecked: true, flagCount: 212, flagsError: '' },
  { path: 'C:\\Packstring\\builds\\b6123-cuda12\\llama-server.exe', label: 'b6123 CUDA 12', framework: 'CUDA', version: 'b6123', source: 'downloaded', env: null, sizeBytes: 410_000_000, benchPath: '', checked: true, devices: null, gpus: [1], error: '', flagsChecked: true, flagCount: 214, flagsError: '' },
];

const rec = (i: number, model: string, client: string, status: number, secs: number, inT: number, outT: number, tps: number): M.HistoryRecord => ({
  key: `r${i}`, runId: 'demo', id: i, timestamp: ago(secs), src: 'proxy', client, clientLabel: client, model, task: 'chat', route: '/v1/chat/completions', requestPath: '/v1/chat/completions',
  status, durationMs: Math.round((outT / Math.max(tps, 1)) * 1000) + 300, captureId: '', hasCapture: false,
  tokens: { cacheTokens: 0, draftTokens: 0, draftAcceptedTokens: 0, inputTokens: inT, outputTokens: outT, reasoningTokens: 0, promptTokensPerSecond: 1380, tokensPerSecond: tps },
});
export const history = (): M.HistoryPage => {
  const records = [
    rec(9, 'qwen3-30b-a3b', 'Open WebUI', 200, 12, 1840, 612, 97.1),
    rec(8, 'qwen3-30b-a3b', 'VS Code', 200, 95, 5320, 210, 92.4),
    rec(7, 'gemma-3-12b', 'Open WebUI', 200, 1300, 920, 301, 43.3),
    rec(6, 'qwen3-embed-0.6b', 'Indexer', 200, 1500, 412, 0, 0),
    rec(5, 'llama-3.3-70b', 'Open WebUI', 200, 3600, 2210, 480, 11.8),
    rec(4, 'devstral-small', 'VS Code', 499, 4100, 7300, 12, 31.0),
    rec(3, 'qwen3-30b-a3b', 'curl', 200, 5200, 64, 128, 99.0),
  ];
  return { records, total: records.length, models: ['qwen3-30b-a3b', 'gemma-3-12b', 'devstral-small', 'llama-3.3-70b', 'qwen3-embed-0.6b'], clients: ['Open WebUI', 'VS Code', 'Indexer', 'curl'], statuses: [200, 499], error: '' };
};

let seq = 0;
const entry = (secs: number, source: string, level: string, text: string, m = ''): LS.Entry => ({ seq: ++seq, time: ago(secs), source, model: m, level, text });
export const logs = (): M.LogPage => {
  seq = 0;
  const entries = [
    entry(5400, 'packstring', 'info', 'Started llama-swap v171 on http://localhost:8080'),
    entry(5390, 'llama-swap', 'info', 'Loaded config with 5 models'),
    entry(1320, 'model', 'info', 'srv  load_model: loading model', 'qwen3-30b-a3b'),
    entry(1310, 'model', 'info', 'llama_kv_cache: size = 1632.00 MiB (32768 cells, 48 layers, 2/2 seqs), K (q8_0), V (q8_0)', 'qwen3-30b-a3b'),
    entry(1302, 'model', 'info', 'srv  init: server is listening on http://127.0.0.1:5801', 'qwen3-30b-a3b'),
    entry(4100, 'llama-swap', 'warn', 'Request cancelled by client after 3.1 s', 'devstral-small'),
    entry(60, 'model', 'info', 'slot launch_slot_: id 1 | task 413 | processing task', 'qwen3-30b-a3b'),
    entry(30, 'model', 'info', 'load_tensors: offloaded 49/49 layers to GPU', 'gemma-3-12b'),
    entry(12, 'model', 'info', 'prompt eval time = 1290.11 ms / 1840 tokens (1426.2 tokens per second)', 'qwen3-30b-a3b'),
  ].sort((a, b) => a.time.localeCompare(b.time));
  entries.forEach((e, i) => (e.seq = i + 1));
  return { entries, lastSeq: entries.length };
};

export const repos = (): HF.Repo[] => [
  { id: 'unsloth/Qwen3-30B-A3B-GGUF', author: 'unsloth', name: 'Qwen3-30B-A3B-GGUF', downloads: 412000, likes: 310, updated: ago(86400 * 20), gated: false, pipeline: 'text-generation', tags: ['gguf', 'moe'], vision: false },
  { id: 'ggml-org/gemma-3-12b-it-GGUF', author: 'ggml-org', name: 'gemma-3-12b-it-GGUF', downloads: 198000, likes: 120, updated: ago(86400 * 60), gated: false, pipeline: 'image-text-to-text', tags: ['gguf'], vision: true },
  { id: 'mistralai/Devstral-Small-2507_gguf', author: 'mistralai', name: 'Devstral-Small-2507_gguf', downloads: 88000, likes: 95, updated: ago(86400 * 90), gated: false, pipeline: 'text-generation', tags: ['gguf'], vision: false },
  { id: 'Qwen/Qwen3-Embedding-0.6B-GGUF', author: 'Qwen', name: 'Qwen3-Embedding-0.6B-GGUF', downloads: 61000, likes: 70, updated: ago(86400 * 120), gated: false, pipeline: 'feature-extraction', tags: ['gguf'], vision: false },
];

export const configText = `# llama-swap config written by Packstring
healthCheckTimeout: 300
models:
  qwen3-30b-a3b:
    name: Qwen3 30B A3B
    cmd: >
      llama-server --port \${PORT} -m ${MODELS}\\Qwen3-30B-A3B-Q4_K_M.gguf
      --device Vulkan0 -ngl 999 -c 32768 -fa on -ctk q8_0 -ctv q8_0 -np 2
  gemma-3-12b:
    name: Gemma 3 12B
    cmd: >
      llama-server --port \${PORT} -m ${MODELS}\\gemma-3-12b-it-Q4_K_M.gguf
      --device Vulkan1 -ngl 999 -c 16384 -fa on
groups:
  lanes:
    swap: false
    exclusive: false
    members: [qwen3-30b-a3b, gemma-3-12b]
`;

export const configView = (): M.ConfigView => ({
  doc: { path: 'C:\\Packstring\\config.yaml', text: configText, hash: 'demo', modTime: ago(3600) },
  problems: [],
  models: [
    { id: 'qwen3-30b-a3b', name: 'Qwen3 30B A3B', description: '', cmd: '', env: null, ttl: 0, aliases: null, unlisted: false, capacities: null, macros: null, line: 4 },
    { id: 'gemma-3-12b', name: 'Gemma 3 12B', description: '', cmd: '', env: null, ttl: 0, aliases: null, unlisted: false, capacities: null, macros: null, line: 9 },
  ],
});

const GB = 1e9;
const quant = (label: string, gb: number, parts = 1): HF.Quant => ({
  id: label, label, sizeMiB: Math.round((gb * GB) / 1048576), bytes: gb * GB,
  files: Array.from({ length: parts }, (_, i) => ({ path: `${label}/Qwen3-30B-A3B-${label}-0000${i + 1}.gguf`, size: (gb * GB) / parts, sha256: '' })),
});
const qfit = (need: number, overall: string, statuses: string[]): M.QuantFit => ({
  done: true, needMiB: need, expertCount: 128, overall, error: '', fits: statuses.map((status, gpu) => ({ gpu, needMiB: need, availableMiB: 0, headroomMiB: 1024, marginMiB: 0, source: 'estimated', status })),
});
export const exploreDetail = (id: string): M.ExploreDetail => ({
  id, author: id.split('/')[0], name: id.split('/')[1] ?? id, downloads: 412000, likes: 310, updated: ago(86400 * 20),
  gated: false, pipeline: 'text-generation', tags: ['gguf', 'moe'], vision: false, params: 30.5e9, arch: 'qwen3moe', maxCtx: 40960,
  license: 'apache-2.0', tools: true, reasoning: true,
  quants: [quant('Q3_K_M', 14.7), quant('Q4_K_M', 18.6), quant('Q5_K_M', 21.7), quant('Q6_K', 25.1), quant('Q8_0', 32.5, 2)],
  helpers: [], mmproj: [], webURL: `https://huggingface.co/${id}`,
  fits: {
    Q3_K_M: qfit(15800, 'fits', ['fits', 'fits', 'wont-fit']),
    Q4_K_M: qfit(19700, 'fits', ['fits', 'fits-when-free', 'wont-fit']),
    Q5_K_M: qfit(22800, 'fits', ['fits', 'wont-fit', 'wont-fit']),
    Q6_K: qfit(26200, 'split', ['wont-fit', 'wont-fit', 'wont-fit']),
    Q8_0: qfit(33600, 'split', ['wont-fit', 'wont-fit', 'wont-fit']),
  },
  recommended: 'Q4_K_M', inLibrary: { Q4_K_M: `${MODELS}\\Qwen3-30B-A3B-Q4_K_M.gguf` },
  folders: [{ path: MODELS, source: 'Packstring', exists: true }], gpus, defaultCtx: 32768,
});
export const exploreDownloads = (): M.ModelDownload[] => [
  { key: 'dl-1', repo: 'unsloth/Qwen3-30B-A3B-GGUF', quant: 'Q5_K_M', label: 'Q5_K_M', folder: MODELS, done: 9.4 * GB, total: 21.7 * GB, file: 'Qwen3-30B-A3B-Q5_K_M.gguf', state: 'running', error: '', path: '' },
];
export const exploreReadme = `# Qwen3-30B-A3B GGUF

Quantised GGUF files of **Qwen3-30B-A3B**, a mixture-of-experts model with 30.5B parameters, of which 3.3B are active per token.

| Quant | Size | Notes |
|---|---|---|
| Q4_K_M | 18.6 GB | Good default |
| Q5_K_M | 21.7 GB | Higher quality |
| Q8_0 | 32.5 GB | Near lossless |
`;

// A made-up paired Linux host for the host page (#host:workstation).
const rgpu = (id: string, name: string, vendor: string, totalMiB: number, usedMiB: number, util: number, temp: number, power: number) => ({
  id, name, vendor, totalMiB, integrated: false, available: true,
  sample: { memoryAvailable: true, usedMiB, freeMiB: totalMiB - usedMiB, utilAvailable: true, utilPct: util, tempAvailable: true, tempC: temp, powerAvailable: true, powerW: power },
});
const rmodel = (id: string, name: string, gpu: string, state: string, measured: number, estimated = 0) => ({
  id, name, gpuIds: [gpu], backend: 'llama.cpp Vulkan', state, notes: [], loadStage: '', estimatedMiB: estimated, measuredMiB: measured,
});
export const remoteSnapshot = (hostId: string): M.RemoteSnapshot => {
  const meta = { hostId, agentVersion: '0.6.0', observedAt: ago(2), snapshotGeneration: 42 };
  const g0 = rgpu('gpu0', 'NVIDIA GeForce RTX 3090', 'nvidia', 24576, 18900, 37, 61, 212);
  const g1 = rgpu('gpu1', 'NVIDIA GeForce RTX 3060', 'nvidia', 12288, 2100, 0, 38, 19);
  return {
    hostId, fetchedAt: ago(1),
    info: { ...meta, displayName: 'Workstation', os: 'Ubuntu 24.04', apiMin: 1, apiMax: 1, capabilities: ['lanes', 'models', 'logs'] },
    health: { ...meta, agent: 'healthy', llamaSwap: 'healthy', gateway: 'healthy' },
    gpus: { ...meta, gpus: [g0, g1] },
    lanes: {
      ...meta,
      lanes: [
        { gpu: { id: 'gpu0', name: g0.name }, models: [rmodel('qwen3-32b', 'Qwen3 32B', 'gpu0', 'ready', 18400), rmodel('mistral-small-24b', 'Mistral Small 3.2 24B', 'gpu0', 'stopped', 0, 16200)], poolMiB: 24000, plannedMiB: 18400, realFreeMiB: 5676 },
        { gpu: { id: 'gpu1', name: g1.name }, models: [rmodel('gemma-3-4b', 'Gemma 3 4B', 'gpu1', 'stopped', 0, 4100)], poolMiB: 12000, plannedMiB: 0, realFreeMiB: 10188 },
      ],
      split: [], unpinned: [],
    },
    models: {
      ...meta,
      models: [
        { id: 'qwen3-32b', name: 'Qwen3 32B', aliases: ['chat'], status: 'ready', ready: true, inferenceBaseUrl: 'http://workstation.local:8080/v1' },
        { id: 'mistral-small-24b', name: 'Mistral Small 3.2 24B', aliases: [], status: 'stopped', ready: false, inferenceBaseUrl: 'http://workstation.local:8080/v1' },
        { id: 'gemma-3-4b', name: 'Gemma 3 4B', aliases: [], status: 'stopped', ready: false, inferenceBaseUrl: 'http://workstation.local:8080/v1' },
      ],
    },
    logs: {
      ...meta, truncated: false,
      entries: [
        { time: ago(900), source: 'llama-swap', level: 'info', text: 'Loaded config with 3 models' },
        { time: ago(600), source: 'model', model: 'qwen3-32b', level: 'info', text: 'srv  init: server is listening on http://127.0.0.1:5800' },
        { time: ago(30), source: 'model', model: 'qwen3-32b', level: 'info', text: 'prompt eval time = 812.40 ms / 1210 tokens' },
      ],
    },
    session: { deviceId: 'demo-device', label: 'This PC', scope: 'control', actions: ['load', 'unload', 'swap'] },
  } as unknown as M.RemoteSnapshot;
};
