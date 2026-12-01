# Contributing

Thanks for helping! Packstring is a Windows companion for
[llama-swap](https://github.com/mostlygeek/llama-swap) and llama.cpp.
Issues and pull requests go to the public repo,
[Packstring/packstring](https://github.com/Packstring/packstring).

## Ground rules

1. **Issue first.** Every PR links an issue where the change was agreed.
   Typo and small doc fixes are the only exception.
2. **One open PR at a time** for first-time contributors, so reviews stay
   quick.
3. **AI-assisted work is welcome: code, issues and PRs.** You are responsible
   for it:
   - you have read all of it, and you understand it;
   - you ran it, and you say how you tested it, on which GPUs;
   - the issue describes a problem you actually hit, or a feature you'd
     actually use;
   - you answer review questions yourself.

   PRs that nobody has run, or issues with invented details, will be closed.
4. **Stay in scope.** Packstring manages llama-swap and llama.cpp. It isn't a
   chat, RAG or agent app, and it never forks or patches llama-swap. See the
   non-goals in [`docs/MVP-SPEC.md`](docs/MVP-SPEC.md#2-goals-and-non-goals)
   and the plan in [`docs/ROADMAP.md`](docs/ROADMAP.md). Out-of-scope requests
   are labelled `wontfix`. That isn't because they're bad ideas; it keeps the
   project maintainable.
5. **Sign off your commits** under the
   [Developer Certificate of Origin](https://developercertificate.org/)
   (`git commit -s`). There is no CLA. Contributions are accepted under the
   project licence, Apache-2.0 (see [`LICENSE`](LICENSE)).
6. **No secrets or personal details** in issues, logs or commits: API keys,
   Hugging Face tokens, LAN addresses, user names in paths. The diagnostic
   bundle redacts these; check it before you attach it.

When something goes upstream to llama-swap or llama.cpp, follow *their*
contributing rules, which can be stricter than ours.

## Dev setup

You need:
- Windows 10 or 11
- Go (the version in `go.mod`)
- Node 22
- Git
- the Wails v3 CLI and Task, pinned to the versions CI uses:

```powershell
go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
go install github.com/go-task/task/v3/cmd/task@v3.53.1
```

Then:

```powershell
cd frontend; npm ci; cd ..
wails3 generate bindings -ts -i -clean=true
wails3 dev                       # run with hot reload
go test ./internal/...           # backend tests
cd frontend; npm run check       # frontend type and Svelte checks
wails3 build                     # production build into bin/
go test .                        # app package (needs the build's frontend/dist)
```

CI runs the same steps; see `.github/workflows/ci.yml`.

### Working on the UI without the backend

`npm run demo` (in `frontend`, after generating the bindings) serves the UI at
`http://localhost:9246` in any browser and answers every backend call from
made-up data in `frontend/src/demo/`. Open `#performance`, `#models` and so on
and reload to switch page. It needs no GPUs and shows no details from your own
machine, so use it for screenshots. Shared styles, tokens and component
conventions are in [docs/design/ui.md](docs/design/ui.md).

To just build the app once, `.\scripts\build.ps1` checks your tool versions,
installs the pinned Wails and Task CLIs, and runs the steps above up to
`wails3 build` (add `-Agent` to build the Linux agent too).

## Where to start

Look for `good first issue` and `help wanted`. The `internal/flags` parser and
the failure-pattern matcher in `internal/diagnose` are self-contained and
covered by golden-file tests.

## Reviews

One maintainer reviews PRs on a best-effort basis, usually within a few days.
Every PR gets an AI-assisted review as well as a human read. Accepted PRs are
merged with a merge commit, so your commits, authorship and sign-offs are kept
as they are. How that works on our side is in
[`docs/MAINTAINING.md`](docs/MAINTAINING.md).
