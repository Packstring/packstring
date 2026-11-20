// Package configstore loads config.yaml, validates it against llama-swap's
// config-schema.json, and writes it back with comments preserved, a backup and
// an atomic rename. See docs/MVP-SPEC.md §6.2.
package configstore
