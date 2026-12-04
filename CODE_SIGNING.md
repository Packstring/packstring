# Code signing policy

Free code signing provided by [SignPath.io](https://about.signpath.io), certificate by [SignPath Foundation](https://signpath.org)

**Status:** Packstring is applying to SignPath Foundation. Until the application is approved and signing is set up, releases are unsigned; v0.1.34 and earlier are all unsigned. The [release notes](https://github.com/Packstring/packstring/releases) say whether each release is signed.

## What is signed

- `packstring.exe` in the Windows zip, built from this repository's source by the [`release.yml`](.github/workflows/release.yml) workflow on GitHub-hosted runners in [Packstring/packstring](https://github.com/Packstring/packstring).
- Nothing else. The Linux agent tarball is not signed. llama-swap, llama.cpp builds, GPU runtimes and models that Packstring downloads come from their own projects, under their own signatures or none.

Each release's files also carry a GitHub build attestation (`gh attestation verify <file> --repo Packstring/packstring`) and a SHA-256 checksum.

## Team roles

| Role | Who |
| --- | --- |
| Committers and reviewers | [Owners of the Packstring organisation](https://github.com/orgs/Packstring/people?query=role%3Aowner) |
| Approvers | [Owners of the Packstring organisation](https://github.com/orgs/Packstring/people?query=role%3Aowner) |

- Changes from anyone outside the team arrive as pull requests, and a committer reviews each one before it is merged (see [`CONTRIBUTING.md`](CONTRIBUTING.md) and [`GOVERNANCE.md`](GOVERNANCE.md)). Workflow files, build scripts and anything that downloads or runs code get a line-by-line read.
- Every signing request is approved by hand by an approver. Nothing is signed automatically.
- All team members use multi-factor authentication for GitHub and SignPath.

## Privacy policy

This program will not transfer any information to other networked systems unless specifically requested by the user or the person installing or operating it.

In detail:

- Packstring has no telemetry, analytics, crash reporting or automatic update check.
- It contacts GitHub (`api.github.com` and GitHub release downloads) only when you open the llama.cpp builds panel or start a download, and Hugging Face (`huggingface.co`) only when you search for, inspect or download a model. Those services' own privacy policies apply: [GitHub](https://docs.github.com/site-policy/privacy-policies/github-general-privacy-statement), [Hugging Face](https://huggingface.co/privacy).
- A Hugging Face token, if you add one, is stored encrypted with Windows DPAPI for your Windows account and is sent only to Hugging Face.
- LAN sharing and remote hosts are off until you turn them on. When on, Packstring serves or contacts only the machines you configure.
- Packstring changes system settings (a Windows service, a firewall rule, shortcuts) only when you ask, and can remove each of them again from Settings. The README's [Uninstall](README.md#uninstall) section lists every folder it writes to.
