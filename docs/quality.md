# Quality dashboard

Use the [GitHub Actions runs](https://github.com/projectbluefin/media-writer/actions)
to see the current results for Bluefin Media Writer. On a pull request, open
**Checks** to see the jobs for that change.

| Area | Live results | Where to look |
| --- | --- | --- |
| Linux app | [Linux CI](https://github.com/projectbluefin/media-writer/actions/workflows/linux.yml) | Build and test job logs |
| macOS app | [Selftest](https://github.com/projectbluefin/media-writer/actions/workflows/macos-selftest.yml) | Test job logs |
| Windows app | [Windows CI](https://github.com/projectbluefin/media-writer/actions/workflows/windows-ci.yml) | Fast-tier job logs and the `go-coverage` artifact |
| Windows migration | [Nightly tests](https://github.com/projectbluefin/media-writer/actions/workflows/windows-e2e-nightly.yml) | End-to-end job logs and run artifacts |
| Browser ISO builder and USB writer | [ISO builder CI](https://github.com/projectbluefin/media-writer/actions/workflows/iso-builder-ci.yml) | Test job logs and coverage steps for the Go packages |
| Linux migration engine | [bootc-migrate CI](https://github.com/projectbluefin/media-writer/actions/workflows/bootc-migrate-ci.yml) | Line coverage in the run summary |
| Workflow files | [Workflow lint](https://github.com/projectbluefin/media-writer/actions/workflows/actionlint.yml), [Actions security](https://github.com/projectbluefin/media-writer/actions/workflows/actions-security.yml) | Job logs and annotations |

## Review a change

1. Open the pull request's **Checks** tab and check the commit SHA for the run.
2. Open each failed job and find the first failed step. Read its log and open
   any related artifact from the run summary.
3. Record the run link, commit SHA, and result in the pull request. Mark checks
   that did not start as **not run**.

For default-branch failures, see the [open CI alerts](https://github.com/projectbluefin/media-writer/issues?q=is%3Aissue+is%3Aopen+in%3Atitle+%22failed+on+main%22).
Each [CI alert](../.github/workflows/ci-alert.yml) has a link to its run.
Each workflow has its own alert, titled `[CI] <workflow name> failed on main`.
