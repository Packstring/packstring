# Third-party notices

This file describes the third-party components distributed by Packstring. The
release archives also contain `THIRD_PARTY_LICENSES.txt`, generated during the
build from the linked Go modules, the production frontend dependency tree in
`frontend/package-lock.json`, and the Inter font licence. The generated file
contains the complete text of every matching `LICENSE*`, `LICENCE*`,
`COPYING*`, `NOTICE*` and `COPYRIGHT*` file found at each dependency's root.
If an npm package omits those files from its published archive, the generated
bundle records its `package.json` licence declaration and metadata instead.

The generator covers both compiled targets: the Windows app and the Linux
agent. It fails if a Go module has no matching licence or notice file; npm
packages without a standalone file must at least declare a licence in their
package metadata.

The main components, for a quick overview (the generated file is the complete list):

| Component | Licence |
|---|---|
| Wails v3 (github.com/wailsapp/wails) | MIT |
| @wailsio/runtime | MIT |
| Svelte | MIT |
| Monaco Editor 0.52.2 (pinned: monaco-yaml needs its pre-0.55 worker API) | MIT |
| monaco-yaml | MIT |
| marked 18.1.3 (model README rendering) | MIT |
| DOMPurify 3.4.17 (README sanitising) | MPL-2.0 or Apache-2.0 (used under Apache-2.0) |
| gopkg.in/yaml.v3 | MIT and Apache-2.0 |
| github.com/santhosh-tekuri/jsonschema/v6 | Apache-2.0 |
| golang.org/x/sys | BSD-3-Clause |
| github.com/gpustack/gguf-parser-go (VRAM estimates) | MIT |
| github.com/json-iterator/go (via gguf-parser-go) | MIT |
| github.com/modern-go/concurrent, github.com/modern-go/reflect2 (via gguf-parser-go) | Apache-2.0 |
| github.com/smallnest/ringbuffer (via gguf-parser-go) | MIT |
| gonum.org/v1/gonum (via gguf-parser-go) | BSD-3-Clause |
| llama-swap config-schema.json and example config (vendored in internal/configstore, v274) | MIT |
| Inter font (frontend/public/Inter-Medium.ttf) | SIL Open Font License 1.1 (see `frontend/Inter Font License.txt`) |
