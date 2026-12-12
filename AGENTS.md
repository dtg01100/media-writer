# AGENTS.md: agent guide for projectbluefin/media-writer

## Scope of this fork

This fork (`projectbluefin/media-writer`) has a strict scope:

- **Bluefin Dakota only:** It installs **Bluefin Dakota** (`ghcr.io/projectbluefin/dakota*`) only. It does not support `ghcr.io/ublue-os/*`, TunaOS, or other images.
- **Windows and Linux only:** It supports Windows (`windows/`), Linux (`linux/`, `bootc-migrate/`), and the browser ISO builder (`iso-builder/`). **It does not support Macs or macOS** (neither Apple Silicon nor Intel Macs). Do not port upstream `macos/` PRs or add Mac features.
- **No Anaconda:** Bluefin Dakota does not use Anaconda. Do not add or port Anaconda partition or btrfs layout tests or workarounds.
- **No blind upstream ports:** Do not port `tuna-os/media-writer` PRs that add Macs, Anaconda, or non-Dakota images. [`docs/upstream-ports.md`](docs/upstream-ports.md) has the check and the port steps.
- **Rule order:** These fork-scope rules in root `AGENTS.md` always win over any upstream notes in subtree `AGENTS.md` files.

Bluefin Media Writer is one repository for Bluefin Dakota on Windows and Linux:
an app for each supported OS, the browser ISO builder, and the migration engine.
[`README.md`](README.md) lists the directories and the status.

Each supported directory (`windows/`, `iso-builder/`, `bootc-migrate/`) has its
own `AGENTS.md`. Root `AGENTS.md` fork-scope rules always win over subtree files.
`macos/` is unsupported upstream code from `tuna-os/media-writer`.

## Keep docs and the website up to date

Some changes need a docs update. Examples are what an app does, a screen, a step,
a supported system and an availability. Update the docs in the same PR. Or open a
linked PR at once and name it in the first PR.

| Fact | Where |
|---|---|
| The directories and the status of the apps | `README.md` |
| Status and plans of one app | `windows/docs/status.md` and the roadmaps in each supported directory |
| Pictures of every screen | The `screenshots` branch. The `Screenshots` workflow writes it. Do not edit it by hand. |
| Name, app id, icons and links | `brand/brand.json`. Run `python3 brand/apply.py`. |

## Rules

- A claim counts only with a run id and with pictures that you opened. Mark each
  unproven item as unproven. Use "proven", "unproven" and "not run".
- Every PR review follows the rubric in [`docs/review-rubric.md`](docs/review-rubric.md).
- [`SECURITY-AI.md`](SECURITY-AI.md) summarizes the agent safeguards and the
  private security report channel.
- A publish needs the owner's explicit OK for each request. This covers
  `release.yml`, `windows-release.yml`, `windows-winget-publish.yml` and
  `bootc-migrate-release.yml`.
- Use hosted GitHub runners first. Use other hardware only with evidence that a
  hosted runner cannot do the job.
- Never bypass a check. Never force-push. Never push to another agent's branch.
  Merge through the merge queue.
- Do not touch secrets, environments, signature keys or package visibility.
- Never post to another organization. Write the draft for the owner.
- Never raise `.ste-budget`. It is 0 here. Run `ste-lint.mjs` on your prose.
- A test must not pin the text of a sentence.

## Working alongside Hive

This repository is worked by Hive, an automated agent fleet that claims
issues labelled `stage/010-actionable` + `approved-direction`. If you are
an agent that is not Hive, feed and unblock that pipeline rather than
running a parallel one. Canonical guidance:
<https://github.com/tuna-os/.github/blob/main/AGENTS.md#working-alongside-hive>

- Don't implement or open a PR covering a `stage/010-actionable` +
  `approved-direction` issue unless a maintainer explicitly directs you to;
  skip anything with a live `hive:claim`, `stage/020-claimed`, or
  `stage/030-pr-in-progress`.
- Shape Hive-ready issues (problem, evidence, scope, acceptance
  checklist) instead of writing parallel PRs, and never add
  `approved-direction` to your own filings. That is a human signal.
- An open PR covering an issue locks Hive out of it
  (`stage/040-covered-by-pr`), even if red or abandoned: land promptly
  or close it and release the issue. Resolve review threads promptly.
- Be CI-light: never re-run a full suite to check greenness (cancelled
  is not failed), don't push no-op branch updates, batch related changes.
- Label honestly (`epic` is never-claim; `stage/045-needs-decision`
  parks for a maintainer ruling) and don't strip Hive's `stage/*`,
  `agent/*`, or `hive/*` labels.
- Security-sensitive work (auth, crypto, canonicalisation,
  account-recovery, sec-check findings) stays human-gated: shape the
  issue, flag the risk, and stop.
