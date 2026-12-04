// Demo mode (`npm run demo`): answers every Wails call from fixtures so the
// UI runs in a plain browser with no Go backend. main.ts loads this only when
// vite runs with `--mode demo`, so production builds never include it.
import { setTransport, objectNames } from '@wailsio/runtime';
import methods from 'virtual:demo-methods';
import * as F from './fixtures';

const fixtures: Record<string, (...args: any[]) => unknown> = {
  'GPUService.List': () => F.gpus,
  'GPUService.Sample': F.samples,
  'LanesService.Get': F.lanes,
  'LanesService.Busy': () => [{ id: 'qwen3-30b-a3b', name: 'Qwen3 30B A3B', requests: 1, unknown: false }],
  'LanesService.RunningIDs': () => ['qwen3-30b-a3b', 'gemma-3-12b'],
  'PerfService.Get': F.perf,
  'CatalogService.Get': F.catalog,
  'SupervisorService.Info': F.supervisor,
  'SupervisorService.Logs': () => F.logs().entries?.filter((e) => e.source !== 'model').map((e) => e.text) ?? [],
  'ModelsService.Library': F.library,
  'ModelsService.Backends': F.backends,
  'ModelsService.Downloads': () => [],
  'HistoryService.Get': F.history,
  'HistoryService.Models': () => F.history().models,
  'HistoryService.BodiesEnabled': () => false,
  'LogService.Query': F.logs,
  'LogService.Since': () => ({ entries: [], lastSeq: F.logs().lastSeq }),
  'LogService.Models': () => ['qwen3-30b-a3b', 'gemma-3-12b', 'devstral-small'],
  'LogService.Folder': () => 'C:\\Packstring\\logs',
  'ExploreService.Search': F.repos,
  'ExploreService.SearchFilters': () => ({ task: '', moeOnly: false }),
  'ExploreService.Account': () => ({ signedIn: false, user: '', error: '' }),
  'ExploreService.Downloads': F.exploreDownloads,
  'ExploreService.Detail': F.exploreDetail,
  'ExploreService.Readme': () => F.exploreReadme,
  'ConfigService.Load': F.configView,
  'ConfigService.Validate': () => [],
  'ConfigService.History': () => [],
  'ConfigService.SchemaVersion': () => 'v171',
  'ConfigService.SchemaJSON': () => '{}',
  'ConfigService.Models': () => F.configView().models,
  'InstallerService.Info': () => ({ show: false, installed: true, installedPath: 'C:\\Users\\demo\\AppData\\Local\\Programs\\Packstring\\packstring.exe', createdShortcuts: ['C:\\Users\\demo\\Desktop\\Packstring.lnk'] }),
  'InstallerService.Uninstall': () => ({ quitting: false, kept: ['C:\\Users\\demo\\AppData\\Roaming\\Packstring', 'C:\\Users\\demo\\AppData\\Local\\Packstring'] }),
  'RemoteHostsService.List': () => [{ id: 'workstation', label: 'Workstation', sshHost: 'workstation', address: 'workstation.local' }],
  'RemoteHostsService.Snapshot': F.remoteSnapshot,
  'UIService.Zoom': () => 1,
  'UIService.ZoomBy': () => 1,
  'UIService.Version': () => 'v0.9.0-demo',
  'UIService.ReadmeImages': () => true,
  'LANService.Status': () => ({ running: false, url: '', error: '', usage: [{ keyId: 'k1', label: 'Laptop', day: '2026-12-01', requests: 12, promptTokens: 1200, generatedTokens: 800, models: [{ model: 'qwen', requests: 8, promptTokens: 900, generatedTokens: 600 }, { model: 'embed', requests: 4, promptTokens: 300, generatedTokens: 200 }] }] }),
  'LANService.ListKeys': () => [{ id: 'k1', label: 'Laptop', last4: 'q7Rz', priority: 'normal', maxInFlight: 2, tokensPerDay: 0, requestsPerMinute: 0, concurrentRequests: 0 }],
  'LANService.FirewallStatus': () => true,
  'LANService.FirewallInfo': () => ({ thirdParty: [], program: 'Packstring.exe' }),
  // Sharing stays off so no network addresses show in demo screenshots.
  'SupervisorService.GetSettings': () => ({
    llamaSwapPath: '', configPath: '', listen: '', autoStart: true, restoreLastModels: true,
    lanShare: false, lanAddress: '', lanPort: 8081, lanKeys: [], lanBatchSwaps: true, lanSwapDwellSeconds: 30, lanQueueTimeoutSeconds: 120,
    modelDirs: [], backends: [], skipLMStudio: false, pinnedModels: [], useBenchmarkSelection: true, zoom: 1, showHistoryBodies: false, hfUser: '', hideReadmeImages: false,
  }),
  'LANService.Interfaces': () => [],
  'PresetsService.List': () => [],
  'ProfilesService.List': () => [],
  'ProfilesService.Schedules': () => [],
  'BenchService.Results': () => [],
};

setTransport({
  async call(objectID: number, _method: number, _window: string, args: any) {
    if (objectID !== objectNames.Call || !args) return null;
    const name = (methods as Record<number, string>)[args.methodID];
    const fn = name ? fixtures[name] : undefined;
    if (!fn) {
      if (name) console.debug('demo: no fixture for', name);
      return null;
    }
    return structuredClone(fn(...(args.args ?? [])));
  },
});
