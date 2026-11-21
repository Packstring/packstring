// Package configstore loads, validates and writes llama-swap's config.yaml.
// See docs/MVP-SPEC.md §6.2.
//
// Design rules:
//   - Raw text saves are written exactly as given, never re-serialised.
//   - Form edits (SetValue, AddMapping) splice only the bytes of the value
//     being changed, so every other byte (comments, ordering, anchors,
//     blank lines) stays identical. Each edit is verified by re-parsing:
//     the new document must equal the old one plus exactly that change.
//   - Validation is two layers: the vendored config-schema.json (fast,
//     with line numbers) and `llama-swap -validate` (authoritative).
//   - Saves write a timestamped backup first, then replace the file
//     atomically, and refuse to overwrite changes made on disk since load.
package configstore
