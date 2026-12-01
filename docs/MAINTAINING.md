# Maintaining Packstring

This is for maintainers. Contributors should read [CONTRIBUTING.md](../CONTRIBUTING.md).

## Two repositories

| | Private working repo | Public repo |
|---|---|---|
| Where | `fredheathcote007/packstring` | [`Packstring/packstring`](https://github.com/Packstring/packstring) |
| Role | Day-to-day work: branches, PRs, releases | Read-only mirror plus community issues and PRs |
| CI runner | Self-hosted (`RUNNER=self-hosted` repo variable) | GitHub's `windows-latest` (variable unset) |
| Automated review | Gemini Code Assist | None; maintainers review with `/code-review` |
| Who writes `main` and tags | Maintainers, through merged PRs | Only the mirror's deploy key (rulesets block everyone else) |

**The mirror.** `.github/workflows/mirror.yml` runs in the private repo on every push to `main` and every `v*` tag.
- It pushes `main` and all `v*` tags to the public repo with the write deploy key stored in the `PUBLIC_MIRROR_KEY` secret.
- It never forces. If public `main` has diverged or a public tag has moved, the job fails, and a person has to look.
- It never pushes other branches, and never runs on PRs.

**Releases** still publish from the private repo. The public repo's `release.yml` stays skipped until the public repo sets `PUBLISH_RELEASES=true`. See #160 and #163.

## Never do these

- **Never register a self-hosted runner on the public repo or the Packstring org.** Anyone can open a PR there, and the self-hosted runner is a real PC on a home network.
- **Never fetch an unreviewed contributor's commits into the private repo.** Private CI runs on that same PC, so a fetched branch is code that will run there.
- **Never push to public `main` by hand.** Everything reaches it through the mirror.

## Taking a community PR

1. **Triage on the public repo.** It needs a linked issue, DCO sign-offs (`Signed-off-by`), and a scope that fits [MVP-SPEC](MVP-SPEC.md).
2. **Review on the public repo.** Gemini isn't installed there, so run Claude Code's `/code-review` on the PR (for example `/code-review high <PR URL>`) and read the diff yourself. Workflow changes (`.github/`), build scripts and anything that downloads or runs code need a line-by-line read.
3. **Let public CI run.** First-time contributors' workflows wait for approval: the public repo requires approval for all outside contributors. Approve only after reading the diff. Public CI runs on GitHub's runners, never on the self-hosted one.
4. **Bring the exact reviewed commits into private.**
   ```powershell
   git fetch https://github.com/Packstring/packstring.git refs/pull/<N>/head:refs/heads/community/pr-<N>
   git log --format='%H %an %s' origin/main..community/pr-<N>   # check it matches what you reviewed
   git push origin community/pr-<N>
   ```
   Then open a private PR from `community/pr-<N>`, let private CI and Gemini run, and **merge with a merge commit**. Don't squash or rebase: that keeps the contributor's authorship and sign-offs, and keeps the commit IDs.
5. **The mirror finishes the job.** Once the merge reaches public `main`, GitHub marks the public PR as merged, because its commits are now on `main`. Add a short thank-you comment.

If the contributor pushes again after your review, start again at step 2 with the new commits.

## Authorship

Commits in this repo use the author name "Packstring maintainer" (set in the repo's local git config) and the GitHub noreply address. Web-UI merges use the GitHub profile's display name, so keep that set to "Packstring maintainer" too. Contributors' own commits keep their own names.
