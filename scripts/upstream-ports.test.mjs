import test from "node:test";
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

import {
  canonicalRef,
  defaultScopePath,
  extractRefs,
  indexCommits,
  isBookkeeping,
  judgeScope,
  listRows,
  main,
  normalizeRef,
  parseArgs,
  parseLog,
  parseUpstreamRef,
  pathsFromFile,
  readForkScope,
  splitRef,
  unsupportedTree,
} from "./upstream-ports.mjs";

const HERE = dirname(fileURLToPath(import.meta.url));
const SCRIPT = join(HERE, "upstream-ports.mjs");

function tempDir(prefix = "upstream-ports-") {
  return mkdtempSync(join(tmpdir(), prefix));
}

function gitRepo(commits) {
  const dir = tempDir("upstream-ports-repo-");
  const git = (...args) =>
    execFileSync(
      "git",
      ["-c", "user.name=Test", "-c", "user.email=test@example.com", ...args],
      { cwd: dir, encoding: "utf8" },
    );
  git("init", "-q");
  for (const { subject, body } of commits) {
    const args = ["commit", "-q", "--allow-empty", "-m", subject];
    if (body) args.push("-m", body);
    git(...args);
  }
  return dir;
}

function run(args, options = {}) {
  return spawnSync(process.execPath, [SCRIPT, ...args], {
    encoding: "utf8",
    ...options,
  });
}

test("normalizeRef accepts the spellings a watch issue uses", () => {
  assert.equal(
    normalizeRef("tuna-os/media-writer#195"),
    "tuna-os/media-writer#195",
  );
  assert.equal(
    normalizeRef("tuna-os/media-writer/pull/195"),
    "tuna-os/media-writer#195",
  );
  assert.equal(
    normalizeRef("https://github.com/tuna-os/media-writer/pull/195"),
    "tuna-os/media-writer#195",
  );
  assert.equal(normalizeRef("Tuna-Os/Media-Writer#195"), "tuna-os/media-writer#195");
  assert.throws(() => normalizeRef("#195"), /not an upstream pull request/);
  assert.throws(() => normalizeRef("tuna-os/media-writer"), /not an upstream pull request/);
});

test("canonicalRef lower-cases the repository and drops a padded number", () => {
  assert.equal(canonicalRef("Owner/Repo", "012"), "owner/repo#12");
});

test("splitRef splits a canonical reference", () => {
  assert.deepEqual(splitRef("tuna-os/media-writer#195"), {
    owner: "tuna-os",
    repo: "media-writer",
    number: 195,
  });
  assert.throws(() => splitRef("tuna-os#195"), /not an upstream pull request/);
});

test("extractRefs finds every reference and ignores a bare number", () => {
  const text = [
    "Port of tuna-os/media-writer#176.",
    "See https://github.com/tuna-os/media-writer/pull/175 for the report.",
    "Hive-Spec: tuna-os/media-writer#174#change",
    "The fork's own #432 is not an upstream reference.",
  ].join("\n");
  assert.deepEqual(extractRefs(text), [
    "tuna-os/media-writer#174",
    "tuna-os/media-writer#175",
    "tuna-os/media-writer#176",
  ]);
  assert.deepEqual(extractRefs("nothing here"), []);
});

test("parseUpstreamRef prefers the watch marker and falls back to the text", () => {
  const marked = [
    "The upstream watch found a pull request.",
    "<!-- upstream-ref: tuna-os/media-writer#195 -->",
    "Also see tuna-os/media-writer#190.",
  ].join("\n");
  assert.equal(parseUpstreamRef(marked), "tuna-os/media-writer#195");
  assert.equal(
    parseUpstreamRef("Port of tuna-os/media-writer/pull/176."),
    "tuna-os/media-writer#176",
  );
  assert.equal(parseUpstreamRef("no reference here"), null);
});

test("parseUpstreamRef picks the upstream reference, not the alphabetical first", () => {
  const body = [
    "Related to bootc-dev/bootc#2368.",
    "Port of tuna-os/media-writer#195.",
    "Earlier context: tuna-os/media-writer#174.",
  ].join("\n");
  assert.equal(parseUpstreamRef(body), "tuna-os/media-writer#195");
  assert.equal(
    parseUpstreamRef(
      "See other/fork#1 and projectbluefin/media-writer#7.",
      "projectbluefin/media-writer",
    ),
    "projectbluefin/media-writer#7",
  );
  assert.equal(parseUpstreamRef("Only other/fork#1."), "other/fork#1");
});

test("parseLog reads git log records and keeps the body", () => {
  const raw = [
    "aaa\x1f2026-12-10\x1ffix: one\x1fPort of tuna-os/media-writer#1.\x1e",
    "\n",
    "bbb\x1f2026-12-11\x1ffeat: two\x1f\x1e",
  ].join("");
  assert.deepEqual(parseLog(raw), [
    { sha: "aaa", date: "2026-12-10", subject: "fix: one", body: "Port of tuna-os/media-writer#1." },
    { sha: "bbb", date: "2026-12-11", subject: "feat: two", body: "" },
  ]);
});

test("indexCommits groups citations and listRows sorts newest first", () => {
  const index = indexCommits([
    { sha: "bbb", date: "2026-12-11", subject: "later", body: "Port of owner/repo#9." },
    { sha: "aaa", date: "2026-12-10", subject: "earlier", body: "Port of owner/repo#9." },
    { sha: "ccc", date: "2026-12-09", subject: "other", body: "Port of owner/repo#8." },
  ]);
  assert.equal(index.get("owner/repo#9").length, 2);
  assert.deepEqual(
    listRows(index).map((row) => [row.ref, row.sha]),
    [
      ["owner/repo#8", "ccc"],
      ["owner/repo#9", "bbb"],
      ["owner/repo#9", "aaa"],
    ],
  );
});

test("readForkScope reads the platform list this repository declares", () => {
  const scope = readForkScope(defaultScopePath());
  assert.ok(scope.unsupportedPlatforms.includes("macos"));
});

test("readForkScope reads a block and refuses an empty one", () => {
  const dir = tempDir();
  const path = join(dir, "boundaries.yml");
  writeFileSync(
    path,
    [
      "version: 1",
      "fork_scope:",
      "  supported_platforms:",
      "    - windows",
      "  unsupported_platforms:",
      '    - "MacOS"',
      "instruction_hierarchy:",
      "  root: AGENTS.md",
      "",
    ].join("\n"),
  );
  assert.deepEqual(readForkScope(path), { unsupportedPlatforms: ["macos"] });

  writeFileSync(path, "version: 1\nfork_scope:\n  supported_platforms:\n    - windows\n");
  assert.throws(() => readForkScope(path), /unsupported_platforms/);
});

test("unsupportedTree matches the platform tree and its workflows only", () => {
  const platforms = ["macos"];
  assert.equal(unsupportedTree("macos/app/main.swift", platforms), "macos");
  assert.equal(unsupportedTree("macos", platforms), "macos");
  assert.equal(unsupportedTree(".github/workflows/macos-build.yml", platforms), "macos");
  assert.equal(unsupportedTree("./macos/README.md", platforms), "macos");
  assert.equal(unsupportedTree("macosx/readme.md", platforms), null);
  assert.equal(unsupportedTree(".github/workflows/windows-ci.yml", platforms), null);
  assert.equal(unsupportedTree("windows/app/main.go", platforms), null);
});

test("isBookkeeping recognises lockfiles only", () => {
  assert.equal(isBookkeeping(".github/workflows/actions.lock"), true);
  assert.equal(isBookkeeping("macos/app/Package.resolved"), false);
  assert.equal(isBookkeeping("bootc-migrate/Cargo.toml"), false);
});

test("judgeScope calls a change out of scope only when nothing else is touched", () => {
  const platforms = ["macos"];

  const macOnly = judgeScope(
    ["macos/app/main.swift", ".github/workflows/macos-selftest.yml"],
    platforms,
  );
  assert.equal(macOnly.decision, "out-of-scope");
  assert.equal(macOnly.kept.length, 0);
  assert.equal(macOnly.excluded.length, 2);

  const macAndLock = judgeScope(
    ["macos/ROADMAP.md", ".github/workflows/macos-move.yml", ".github/workflows/actions.lock"],
    platforms,
  );
  assert.equal(macAndLock.decision, "out-of-scope");
  assert.deepEqual(macAndLock.bookkeeping, [".github/workflows/actions.lock"]);

  const mixed = judgeScope(["macos/app/main.swift", "bootc-migrate/src/lib.rs"], platforms);
  assert.equal(mixed.decision, "in-scope");
  assert.deepEqual(mixed.kept, ["bootc-migrate/src/lib.rs"]);
  assert.deepEqual(mixed.excluded, [{ path: "macos/app/main.swift", platform: "macos" }]);

  assert.equal(judgeScope(["bootc-migrate/src/lib.rs"], platforms).decision, "in-scope");
  assert.equal(judgeScope(["Cargo.lock"], platforms).decision, "unknown");
  assert.equal(judgeScope([], platforms).decision, "unknown");
});

test("pathsFromFile reads every accepted file-list shape", () => {
  const dir = tempDir();
  const stringPath = join(dir, "strings.json");
  writeFileSync(stringPath, JSON.stringify(["macos/a", "windows/b"]));
  assert.deepEqual(pathsFromFile(stringPath), ["macos/a", "windows/b"]);

  const objectPath = join(dir, "objects.json");
  writeFileSync(
    objectPath,
    JSON.stringify({ files: [{ path: "macos/a" }, { path: " " }, { path: "linux/c" }] }),
  );
  assert.deepEqual(pathsFromFile(objectPath), ["macos/a", "linux/c"]);

  const badPath = join(dir, "bad.json");
  writeFileSync(badPath, JSON.stringify({ nope: true }));
  assert.throws(() => pathsFromFile(badPath), /array of files/);
});

test("parseArgs reads commands, flags, and rejects unknown options", () => {
  assert.deepEqual(parseArgs(["check", "owner/repo#1"]), {
    command: "check",
    target: "owner/repo#1",
    range: "HEAD",
    upstream: "tuna-os/media-writer",
    repo: process.env.GITHUB_REPOSITORY || null,
    input: null,
    format: "text",
    help: false,
  });
  assert.equal(parseArgs(["list", "--format", "json"]).format, "json");
  assert.equal(parseArgs(["list", "--range", "upstream/main..HEAD"]).range, "upstream/main..HEAD");
  assert.throws(() => parseArgs(["list", "--repo", "nope"]), /--repo must be owner\/name/);
  assert.throws(() => parseArgs(["list", "--bogus"]), /unknown option/);
  assert.throws(() => parseArgs(["list", "one", "two", "three"]), /unexpected argument/);
});

test("check finds a citation and its exit code separates found from not found", () => {
  const dir = gitRepo([
    { subject: "feat: port one", body: "Port of tuna-os/media-writer#195." },
    {
      subject: "fix: port two",
      body: "Closes https://github.com/tuna-os/media-writer/pull/176",
    },
  ]);

  const found = run(["check", "tuna-os/media-writer#195"], { cwd: dir });
  assert.equal(found.status, 0);
  assert.match(found.stdout, /is cited by 1 commit/);
  assert.match(found.stdout, /feat: port one/);

  const missing = run(["check", "tuna-os/media-writer#999"], { cwd: dir });
  assert.equal(missing.status, 1);
  assert.match(missing.stdout, /no commit cites tuna-os\/media-writer#999/);
});

test("list prints every citation and can emit JSON", () => {
  const dir = gitRepo([
    { subject: "feat: port one", body: "Port of tuna-os/media-writer#195." },
    { subject: "fix: port two", body: "Port of tuna-os/media-writer#176." },
  ]);

  const text = run(["list"], { cwd: dir });
  assert.equal(text.status, 0);
  assert.match(text.stdout, /tuna-os\/media-writer#176/);
  assert.match(text.stdout, /tuna-os\/media-writer#195/);

  const json = run(["list", "--format", "json"], { cwd: dir });
  assert.equal(json.status, 0);
  const rows = JSON.parse(json.stdout);
  assert.deepEqual(
    rows.map((row) => row.ref),
    ["tuna-os/media-writer#176", "tuna-os/media-writer#195"],
  );
  assert.match(rows[0].sha, /^[0-9a-f]{40}$/);
});

test("list reports one upstream and leaves other repositories to --upstream", () => {
  const dir = gitRepo([
    { subject: "feat: port one", body: "Port of tuna-os/media-writer#195." },
    { subject: "fix: another project", body: "Port of bootc-dev/bootc#2368." },
  ]);

  const defaultList = run(["list"], { cwd: dir });
  assert.equal(defaultList.status, 0);
  assert.match(defaultList.stdout, /tuna-os\/media-writer#195/);
  assert.doesNotMatch(defaultList.stdout, /bootc-dev\/bootc#2368/);

  const other = run(["list", "--upstream", "bootc-dev/bootc"], { cwd: dir });
  assert.equal(other.status, 0);
  assert.match(other.stdout, /bootc-dev\/bootc#2368/);
  assert.doesNotMatch(other.stdout, /tuna-os\/media-writer#195/);
});

test("list says so when nothing cites an upstream pull request", () => {
  const dir = gitRepo([{ subject: "chore: nothing", body: "" }]);
  const listed = run(["list"], { cwd: dir });
  assert.equal(listed.status, 0);
  assert.match(listed.stdout, /No commit cites a pull request from tuna-os\/media-writer/);
});

test("scope judges a file list from --input and sets the exit code", () => {
  const dir = tempDir();
  const macOnly = join(dir, "mac.json");
  writeFileSync(macOnly, JSON.stringify(["macos/app/main.swift"]));
  const out = run(["scope", "tuna-os/media-writer#160", "--input", macOnly]);
  assert.equal(out.status, 1);
  assert.match(out.stdout, /out-of-scope/);

  const mixed = join(dir, "mixed.json");
  writeFileSync(mixed, JSON.stringify(["macos/app/main.swift", "bootc-migrate/src/lib.rs"]));
  const inside = run(["scope", "tuna-os/media-writer#140", "--input", mixed]);
  assert.equal(inside.status, 0);
  assert.match(inside.stdout, /in-scope/);
  assert.match(inside.stdout, /left out: macos\/app\/main\.swift/);

  const lockOnly = join(dir, "lock.json");
  writeFileSync(lockOnly, JSON.stringify(["Cargo.lock"]));
  const unknown = run(["scope", "tuna-os/media-writer#166", "--input", lockOnly]);
  assert.equal(unknown.status, 3);

  const json = run([
    "scope",
    "tuna-os/media-writer#160",
    "--input",
    macOnly,
    "--format",
    "json",
  ]);
  const parsed = JSON.parse(json.stdout);
  assert.equal(parsed.ref, "tuna-os/media-writer#160");
  assert.equal(parsed.decision, "out-of-scope");
});

test("main prints usage and returns 2 without a command", () => {
  assert.equal(main([]), 2);
});

test("a failed command exits 2, apart from triage's no-work exit 1", () => {
  const missingIssue = run(["triage"]);
  assert.equal(missingIssue.status, 2);
  assert.match(missingIssue.stderr, /triage needs an issue number/);

  const badIssue = run(["triage", "not-a-number"]);
  assert.equal(badIssue.status, 2);
  assert.match(badIssue.stderr, /not an issue number/);

  const unknown = run(["nope"]);
  assert.equal(unknown.status, 2);
  assert.match(unknown.stderr, /unknown command: nope/);
});
