# Port a fix from the parent project

This fork follows `tuna-os/media-writer`. The upstream watch opens an issue for
each upstream pull request that may need a port. Some of those changes do not
belong here. Some of them are already here under another title. This page says
how to tell them apart, and how to port the rest.

## Scope

This fork installs Bluefin Dakota on Windows and Linux. It does not support Macs
or macOS, Anaconda, or other images. [`AGENTS.md`](../AGENTS.md) states the
rules, and [`.agent/boundaries.yml`](../.agent/boundaries.yml) holds the same
rules for a program.

A change is out of scope when every file it changes is in a tree this fork does
not support. A lockfile does not count as a file here, because it changes after
the other files.

## Check a change

Run `node scripts/upstream-ports.mjs triage <issue>`. The command reads the
upstream reference from the issue. It prints the scope, and it prints each
commit here that cites the pull request.

Run `node scripts/upstream-ports.mjs scope <ref>` to judge one change. It exits
0 when the change is in scope, and 1 when it is out of scope. It exits 3 when it
cannot tell, for example a lockfile-only change. It exits 2 when the command
fails.
Run `node scripts/upstream-ports.mjs list` to see every upstream pull request
that a commit here cites.

## Port the change

1. Use `git cherry-pick -x` when the patch applies without a change.
2. Port the change by hand when the code differs here. Keep the original
   subject.
3. Add `Upstream-PR: tuna-os/media-writer#195` to the commit body. Use the
   number of the pull request that the change comes from.
4. Leave the files of an unsupported tree out of the port.

The citation in step 3 is the evidence that the port is complete: the check in
the previous section finds that commit. The watch does not read commit
messages, so the citation alone does not stop it from asking again. Close the
issue once the port is complete, as for an out-of-scope candidate. The watch
records the closed issue and does not file the pull request again.

`triage` exits 0 while port work remains. It exits 1 when the issue is out of
scope or already ported. It exits 2 when it could not check: a bad argument, a
missing reference, or a `gh` failure.

## Out-of-scope issues in the queue

The watch files a candidate when at least one file from upstream exists here.
The `macos/` tree is still here, so the watch also files pull requests for
macOS. Close
those issues as not planned. The watch records the pull request, and it does not
file it again.

A filter at filing time is a setting of the Hive governor. Only the owner can
change it, so this page is the filter until then.
