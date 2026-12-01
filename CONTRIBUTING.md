# Contributing

Thanks for helping! This project is a Windows desktop companion for
[llama-swap](https://github.com/mostlygeek/llama-swap). We follow the same
norms as upstream, so moving between the two repos feels the same.

## Ground rules

1. **Issue first.** Every PR must link an existing issue where the change was
   discussed. Typo/doc fixes are the only exception.
2. **One open PR at a time** for first-time contributors.
3. **AI-written code is fine. AI-written issues and PRs are not.** Write issue
   and PR descriptions yourself, in your own words.
4. **Stay in scope.** See `docs/MVP-SPEC.md` §2. Out-of-scope requests are
   labelled `wontfix` — not because they're bad ideas, but to keep the project
   maintainable.
5. **Sign off your commits** (Developer Certificate of Origin):
   `git commit -s`. We do not use a CLA. Contributions are accepted under the
   project licence, Apache-2.0 (see `LICENSE`).

## Dev setup

Requirements: Windows 10/11, Go 1.26+, Node 22+, Wails v3 CLI
(`go install github.com/wailsapp/wails/v3/cmd/wails3@latest`).

```powershell
wails3 dev          # run with hot reload
go test ./...       # backend tests
wails3 build        # production build
```

## Where to start

Look for `good first issue`. The `internal/flags` parser and the failure-pattern
matcher are deliberately self-contained and covered by golden-file tests.

## Reviews

We aim to give every first-time PR a response within 48 hours.
