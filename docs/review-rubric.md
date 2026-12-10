# PR review rubric

This page sets the questions for a pull request review. Use it on every PR in
this repository. A review that follows one rubric gives the author the same
signal every time. That signal drives the fixes that raise the quality of the
project. The rubric matches the ACMM Level 3 goal: quality gates with a
feedback loop.

## How to review

1. Read the PR description first. Confirm that it names the issue it closes.
2. Confirm that the change does one job. A PR that mixes jobs gets a note to
   split.
3. Walk the checklist below. Mark each line pass or fail.
4. Run the checks in CI. Do not trust a green badge that you cannot see.
5. Write one review comment. List each issue with a file and a line.
6. Classify every issue: block, or note. A block stops the merge. A note is
   advice for a later PR.
7. Approve, or request changes. Never approve with an open block.

## Checklist

| Line | Question | Pass when |
|---|---|---|
| Fork scope | Does the PR stay within this fork's scope? | Targets Bluefin Dakota (`ghcr.io/projectbluefin/dakota*`) on Windows or Linux only. No `ublue-os/*` or other images, no macOS support, no Anaconda. |
| Scope | Does the PR do one job? | The title, the body and the diff agree. |
| Evidence | Does a claim carry proof? | A run id and a picture that the reviewer opened. |
| Status words | Does the prose use proven, unproven, or not run? | Each status word matches the evidence. |
| Docs | Are docs and README current? | The same PR updates them, or a linked PR is named. |
| Tests | Do the tests cover the change? | New logic has a test. Old tests still pass. |
| Safety | Does the PR touch secrets, keys, or publish workflows? | The change does not touch secrets, environments, keys or package visibility. The owner gave an explicit OK for each publish. |
| Style | Is the prose clear and short? | The STE check passes with the same budget. |
| History | Does the branch rebase cleanly on main? | No force-push. No merge commits in the queue path. |

## Finding classes

| Class | Meaning | Author action |
|---|---|---|
| Block | The change is wrong, unsafe, unproven, or out of fork scope (Macs, non-Dakota images, Anaconda). | Fix or close before merge. |
| Note | The change works. A later PR can do better. | Reply, or open a follow-up issue. |

## After the review

The author replies to each issue. The reviewer confirms each fix. Then the
merge queue takes the PR. If a review finds a pattern that repeats across PRs,
open an issue with the pattern. That issue is the signal that improves the
next change.
