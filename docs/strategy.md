# Strategic dashboard

With Bluefin Media Writer, you can write a USB installer or move a computer
to Bluefin Dakota (`ghcr.io/projectbluefin/dakota*`) on Windows and Linux.
This fork does not support `ublue-os/*` or other images, does not support
Macs or macOS, and does not use Anaconda. Use this page to see how open work
serves those goals and to find the checks behind each change. The links show
the current records in GitHub.

| Question | Where to look |
| --- | --- |
| What should the apps do when a person moves to Bluefin? | [Shared migration steps and planned work](migrators.md) |
| What needs work? | [Open issues](https://github.com/projectbluefin/media-writer/issues?q=is%3Aissue+is%3Aopen) |
| What changes are ready for a review, and what landed? | [Open pull requests](https://github.com/projectbluefin/media-writer/pulls?q=is%3Apr+is%3Aopen+draft%3Afalse) and [merged pull requests](https://github.com/projectbluefin/media-writer/pulls?q=is%3Apr+is%3Amerged) |
| What passed or failed on the main branch? | [Test and build runs on main](https://github.com/projectbluefin/media-writer/actions?query=branch%3Amain) and [open failure reports](https://github.com/projectbluefin/media-writer/issues?q=is%3Aissue+is%3Aopen+in%3Atitle+%22failed+on+main%22) |

## Review work from a coding agent

1. Start with the issue. Read what the change should do for the person who uses
   the app. Follow the link to the pull request to see what the agent changed.
   For Hive work, look for the `Hive-Run` line in a commit message to find the
   issue that started the work.
2. Open **Checks** on the pull request. Open the run for the commit under
   review. Check which app or install path it tested and save the run link
   with the result in the pull request.
3. Use **proven** when the run passed and has the required pictures.
   Use **unproven** if the evidence is incomplete and **not run** for a check
   that did not start. Record any follow-up in the linked issue or open a new
   issue if the change is already complete.
