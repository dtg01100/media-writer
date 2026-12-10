# Contributing

Thank you for your help. This fork installs **Bluefin Dakota**
(`ghcr.io/projectbluefin/dakota*`) on Windows and Linux only. It does **not**
support `ghcr.io/ublue-os/*` or other images, does **not** support Macs or
macOS, and does **not** use Anaconda. The [`README.md`](README.md) lists the
directories.

## Before you start

- Read [`AGENTS.md`](AGENTS.md). It has the rules for people and for agents.
- Each supported app directory (`windows/`, `iso-builder/`, `bootc-migrate/`)
  has its own `AGENTS.md`. Root `AGENTS.md` fork-scope rules always win.
- Do not port upstream `macos/` changes or add Mac features; this fork does
  not support `macos/` (upstream residue).
- `windows/` has its own `CONTRIBUTING.md` with the build and test steps for
  that app. Read it before you change that app.
- For a large change, open an issue first so we can agree on the plan.

## Make a change

1. Fork the repository and start a branch from `main`.
2. Keep the change small and about one thing.
3. Run the build and the tests of the directory you changed. Their commands are
   in that directory's `CONTRIBUTING.md` or `README.md`.
4. Update the docs in the same PR if the change alters what an app does. The
   table in `AGENTS.md` shows where each fact lives.
5. Open a pull request against `main`.

## Commits and pull requests

- Use [Conventional Commits](https://www.conventionalcommits.org/) for the PR
  title, for example `docs: add a contributing guide`.
- Sign off every commit with `git commit -s`. The DCO check blocks the merge
  without a `Signed-off-by` line.
- Fill in the pull request template.
- Do not bypass a check and do not force-push a shared branch.
- Changes merge through the merge queue after review.

## Things that need the owner

Do not touch secrets, keys for signatures, environments or package visibility. A
release or publish workflow needs the owner's explicit OK for each request.

## License

Each directory has its own license. See the table in the `README.md`. Your
contribution uses the license of the directory you change.
