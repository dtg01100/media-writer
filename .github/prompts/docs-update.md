# Update docs after a change

Goal: a change to `<what changed>` needs the docs to match, and the docs must
be updated in the same pull request (or in a linked one named in the first).

Steps:

1. Find every doc that states the changed fact. Check the table in
   [`AGENTS.md`](../../AGENTS.md) for where each kind of fact lives: the
   directory list and status in `README.md`, app status in each supported
   tree's own docs, and names and links in `brand/brand.json` (then run
   `python3 brand/apply.py`).
2. Update each one.
3. If a screen changed, run the screenshots refresh prompt as well.
4. Do not pin the text of a sentence in a test.

Done looks like: no document still describes the old behavior, and the pull
request links every doc pull request it depends on.