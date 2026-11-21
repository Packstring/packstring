// Monaco set up for llama-swap's config.yaml: YAML highlighting, plus
// completion, hover docs and validation from llama-swap's JSON schema.
import * as monaco from 'monaco-editor/esm/vs/editor/editor.api';
import 'monaco-editor/esm/vs/basic-languages/yaml/yaml.contribution';
import { configureMonacoYaml } from 'monaco-yaml';
import EditorWorker from 'monaco-editor/esm/vs/editor/editor.worker?worker';
import YamlWorker from './yaml.worker.ts?worker';

export { monaco };

export const CONFIG_URI = 'file:///config.yaml';

let configured = false;

export function setupMonaco(schemaJSON: string) {
  if (configured) return;
  configured = true;

  (globalThis as any).MonacoEnvironment = {
    getWorker(_: string, label: string) {
      return label === 'yaml' ? new YamlWorker() : new EditorWorker();
    },
  };

  configureMonacoYaml(monaco, {
    enableSchemaRequest: false, // never fetch from the internet
    hover: true,
    completion: true,
    validate: true,
    format: { enable: false }, // never reformat the user's file
    schemas: [
      {
        fileMatch: [CONFIG_URI],
        uri: 'https://github.com/mostlygeek/llama-swap/blob/main/config-schema.json',
        schema: JSON.parse(schemaJSON),
      },
    ],
  });
}

export function prefersDark() {
  return window.matchMedia('(prefers-color-scheme: dark)').matches;
}
