import { readFileSync } from "node:fs";
import { join } from "node:path";
import { defineConfig, type Plugin } from "vite";
import { svelte } from "@sveltejs/vite-plugin-svelte";
import wails from "@wailsio/runtime/plugins/vite";

const BINDINGS = "./bindings/github.com/packstring/packstring";

// demoMethods maps each generated binding's numeric method ID to
// "Service.Method", so demo mode (`npm run demo`) can answer calls from
// fixtures by name. It reads the bindings that `wails3 generate bindings`
// wrote; nothing here ships in a normal build.
function demoMethods(): Plugin {
  const id = "virtual:demo-methods";
  return {
    name: "packstring-demo-methods",
    resolveId: (src) => (src === id ? "\0" + id : null),
    load(src) {
      if (src !== "\0" + id) return null;
      const map: Record<number, string> = {};
      const index = readFileSync(join(BINDINGS, "index.ts"), "utf8");
      for (const [, svc, file] of index.matchAll(/import \* as (\w+) from ['"]\.\/(\w+)\.js['"]/g)) {
        const text = readFileSync(join(BINDINGS, file + ".ts"), "utf8");
        for (const m of text.matchAll(/export function (\w+)\((?:(?!export function)[\s\S])*?\$Call\.ByID\((\d+)/g)) map[Number(m[2])] = `${svc}.${m[1]}`;
      }
      return `export default ${JSON.stringify(map)};`;
    },
  };
}

// https://vitejs.dev/config/
export default defineConfig(({ mode }) => ({
  server: {
    host: "127.0.0.1",
    port: Number(process.env.WAILS_VITE_PORT) || (mode === "demo" ? 9246 : 9245),
    strictPort: true,
  },
  worker: { format: "es" },
  plugins: [svelte(), wails("./bindings"), ...(mode === "demo" ? [demoMethods()] : [])],
}));
