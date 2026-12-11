#!/usr/bin/env node
// Triage helper for the upstream watch's `upstream/port` issues.
//
// Two questions, both about one upstream pull request:
//
//   1. Is the change already in this fork? A port cites the source pull request
//      in its commit message, so a citation is the evidence. Subjects do not
//      match across the divergence, and a port often retitles the change, so
//      the citation is what survives.
//   2. Is the change in this fork's scope? `.agent/boundaries.yml` lists the
//      platforms this fork does not support. A change is out of scope when
//      every file it touches is in one of those trees, plus the lockfiles that
//      follow them.
//
// Usage:
//   node scripts/upstream-ports.mjs list [--range <rev>] [--format text|json]
//   node scripts/upstream-ports.mjs check <ref> [--range <rev>]
//   node scripts/upstream-ports.mjs scope <ref> [--input <file>] [--format text|json]
//   node scripts/upstream-ports.mjs triage <issue> [--repo <owner/name>] [--range <rev>]
//
// A <ref> is `owner/repo#number`, `owner/repo/pull/number`, or its GitHub URL.
//
// Exit codes:
//   list    0 always
//   check   0 = a commit cites the pull request, 1 = none does
//   scope   0 = in scope, 1 = out of scope, 3 = cannot tell
//   triage  0 = port work remains, 1 = no port work remains
//   any     2 = the command failed (bad arguments, gh error, unexpected input)

import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const SCRIPT_DIR = dirname(fileURLToPath(import.meta.url));

// Issues live in the canonical repository, not in a contributor's fork, so a
// clone always looks there unless --repo or GITHUB_REPOSITORY says otherwise.
const DEFAULT_REPO = "projectbluefin/media-writer";
const DEFAULT_UPSTREAM = "tuna-os/media-writer";

// A successful command exits 0, a command-specific negative result exits 1, and
// a failure exits 2 so that triage can tell "no port work remains" from "could
// not check".
const EXIT_ERROR = 2;

const USAGE = `Usage: node scripts/upstream-ports.mjs <command> [options]

Commands:
  list                     List every upstream pull request a local commit cites.
  check <ref>              Say whether a local commit cites an upstream pull request.
  scope <ref>              Judge whether an upstream pull request is in this fork's scope.
  triage <issue>           Judge one upstream/port issue: its scope, and whether it is
                           already ported.

Options:
  --range <rev>            Git revision range for the citation scan (default: HEAD).
  --upstream <owner/name>  The upstream repository list reports (default: tuna-os/media-writer).
  --repo <owner/name>      Repository that holds the issues (default: GITHUB_REPOSITORY
                           or projectbluefin/media-writer).
  --input <path>           Read the pull request's file list from a JSON file instead of gh.
  --format <text|json>     Output format (default: text).
  -h, --help               Show this help.
`;

const REF_INPUT =
  /^(?:https?:\/\/)?(?:www\.)?(?:github\.com\/)?([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)(?:#|\/pull\/)(\d+)$/;

const REPO_PATTERN = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;

// A reference in prose is either `owner/repo#12` or `owner/repo/pull/12`.
const REF_PATTERN = /\b([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)(?:#|\/pull\/)(\d+)\b/g;

const BOOKKEEPING_SUFFIX = ".lock";

/**
 * Canonical form of a repository and pull request number. GitHub is
 * case-insensitive, so every lookup uses the lower-case form.
 * @param {string} repository - owner/name
 * @param {string|number} number - pull request number
 * @returns {string}
 */
export function canonicalRef(repository, number) {
  return `${repository.toLowerCase()}#${Number(number)}`;
}

/**
 * Read an upstream pull request reference from its usual spellings.
 * @param {string} input
 * @returns {string} canonical reference
 */
export function normalizeRef(input) {
  const text = String(input ?? "").trim();
  const match = REF_INPUT.exec(text);
  if (!match) {
    throw new Error(`not an upstream pull request reference: ${text}`);
  }
  return canonicalRef(match[1], match[2]);
}

/**
 * Split a canonical reference into the parts a gh call needs.
 * @param {string} ref
 * @returns {{owner: string, repo: string, number: number}}
 */
export function splitRef(ref) {
  const match = /^([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)#(\d+)$/.exec(ref);
  if (!match) {
    throw new Error(`not an upstream pull request reference: ${ref}`);
  }
  return { owner: match[1], repo: match[2], number: Number(match[3]) };
}

/**
 * Every upstream pull request reference in a piece of text, canonical and
 * deduplicated, in the order the text names them.
 * @param {string} text
 * @returns {string[]}
 */
function refsInOrder(text) {
  const found = [];
  const seen = new Set();
  for (const match of String(text ?? "").matchAll(REF_PATTERN)) {
    const ref = canonicalRef(match[1], match[2]);
    if (seen.has(ref)) continue;
    seen.add(ref);
    found.push(ref);
  }
  return found;
}

/**
 * Every upstream pull request reference in a piece of text, canonical,
 * deduplicated, and sorted. A bare `#12` is not a reference: it names a pull
 * request in whichever repository the reader is looking at.
 * @param {string} text
 * @returns {string[]}
 */
export function extractRefs(text) {
  return refsInOrder(text).sort((a, b) => a.localeCompare(b));
}

/**
 * The upstream reference named by an issue body. The watch writes it as an
 * `<!-- upstream-ref: owner/repo#12 -->` marker. Without the marker, prefer the
 * first reference to the upstream repository, then the first reference in the
 * text: a related pull request from another repository sorts first otherwise.
 * @param {string} body
 * @param {string} [upstream] - owner/name of the upstream repository
 * @returns {string|null}
 */
export function parseUpstreamRef(body, upstream = DEFAULT_UPSTREAM) {
  const text = String(body ?? "");
  const marker = text.match(/<!--\s*upstream-ref:\s*([^\s>]+?)\s*-->/);
  if (marker) {
    try {
      return normalizeRef(marker[1]);
    } catch {
      // Fall through to the references in the text.
    }
  }
  const refs = refsInOrder(text);
  const prefix = `${String(upstream).toLowerCase()}#`;
  return refs.find((ref) => ref.startsWith(prefix)) ?? refs[0] ?? null;
}

/**
 * Parse `git log --format=%H%x1f%ad%x1f%s%x1f%b%x1e` output.
 * @param {string} raw
 * @returns {{sha: string, date: string, subject: string, body: string}[]}
 */
export function parseLog(raw) {
  const commits = [];
  for (const record of String(raw ?? "").split("\x1e")) {
    const text = record.replace(/^\n+/, "");
    if (!text.trim()) continue;
    const [sha = "", date = "", subject = "", body = ""] = text.split("\x1f");
    commits.push({ sha: sha.trim(), date: date.trim(), subject, body });
  }
  return commits;
}

/**
 * Group commits by the upstream pull requests their messages cite.
 * @param {{sha: string, date: string, subject: string, body: string}[]} commits
 * @returns {Map<string, {sha: string, date: string, subject: string}[]>}
 */
export function indexCommits(commits) {
  const index = new Map();
  for (const commit of commits) {
    const refs = extractRefs(`${commit.subject}\n${commit.body}`);
    for (const ref of refs) {
      const entries = index.get(ref) || [];
      if (!entries.some((entry) => entry.sha === commit.sha)) {
        entries.push({
          sha: commit.sha,
          date: commit.date,
          subject: commit.subject,
        });
      }
      index.set(ref, entries);
    }
  }
  return index;
}

/**
 * Flatten an index into rows, newest citation first within each reference.
 * @param {Map<string, {sha: string, date: string, subject: string}[]>} index
 * @returns {{ref: string, sha: string, date: string, subject: string}[]}
 */
export function listRows(index) {
  const rows = [];
  for (const [ref, entries] of index) {
    for (const entry of entries) {
      rows.push({ ref, ...entry });
    }
  }
  rows.sort(
    (a, b) =>
      a.ref.localeCompare(b.ref) ||
      b.date.localeCompare(a.date) ||
      a.sha.localeCompare(b.sha),
  );
  return rows;
}

/**
 * The path of the fork-scope file, resolved from this script so the command
 * works from any directory.
 * @returns {string}
 */
export function defaultScopePath() {
  return join(SCRIPT_DIR, "..", ".agent", "boundaries.yml");
}

/**
 * Read the platforms this fork does not support from the `fork_scope` block of
 * `.agent/boundaries.yml`. The block is a fixed, flat shape, so this reads the
 * one list it needs instead of parsing YAML in general. A missing or empty
 * list is an error: a quiet fallback would judge every change in scope.
 * @param {string} [path]
 * @returns {{unsupportedPlatforms: string[]}}
 */
export function readForkScope(path = defaultScopePath()) {
  const text = readFileSync(path, "utf8");
  const platforms = [];
  let inForkScope = false;
  let inPlatforms = false;
  for (const line of text.split(/\r?\n/)) {
    if (!inForkScope) {
      if (/^fork_scope:\s*$/.test(line)) inForkScope = true;
      continue;
    }
    if (/^\S/.test(line)) break; // Left the block.
    const key = /^ {2}([a-z_]+):\s*$/.exec(line);
    if (key) {
      inPlatforms = key[1] === "unsupported_platforms";
      continue;
    }
    const item = /^\s*-\s*"?([A-Za-z0-9_.-]+)"?\s*$/.exec(line);
    if (item && inPlatforms) platforms.push(item[1].toLowerCase());
  }
  if (!platforms.length) {
    throw new Error(`${path} has no fork_scope.unsupported_platforms list`);
  }
  return { unsupportedPlatforms: platforms };
}

/**
 * The unsupported platform a path belongs to, or null. A platform owns its
 * tree (`macos/...`) and the workflows named after it
 * (`.github/workflows/macos-*.yml`).
 * @param {string} path
 * @param {string[]} platforms
 * @returns {string|null}
 */
export function unsupportedTree(path, platforms) {
  const clean = String(path ?? "").replace(/^\.?\//, "");
  for (const platform of platforms) {
    if (clean === platform || clean.startsWith(`${platform}/`)) return platform;
    if (clean.startsWith(`.github/workflows/${platform}-`)) return platform;
  }
  return null;
}

/**
 * A lockfile changes because other files changed, so it does not decide a
 * change's scope on its own.
 * @param {string} path
 * @returns {boolean}
 */
export function isBookkeeping(path) {
  return String(path ?? "").toLowerCase().endsWith(BOOKKEEPING_SUFFIX);
}

/**
 * Judge one change's scope from the files it touches.
 * @param {string[]} paths
 * @param {string[]} platforms - trees this fork does not support
 * @returns {{decision: "in-scope"|"out-of-scope"|"unknown", reason: string,
 *   kept: string[], excluded: {path: string, platform: string}[], bookkeeping: string[]}}
 */
export function judgeScope(paths, platforms) {
  const files = (Array.isArray(paths) ? paths : [])
    .map((path) => String(path ?? "").trim())
    .filter(Boolean);
  const kept = [];
  const excluded = [];
  const bookkeeping = [];
  for (const path of files) {
    const platform = unsupportedTree(path, platforms);
    if (platform) {
      excluded.push({ path, platform });
    } else if (isBookkeeping(path)) {
      bookkeeping.push(path);
    } else {
      kept.push(path);
    }
  }
  const result = { kept, excluded, bookkeeping };
  if (!files.length) {
    return { ...result, decision: "unknown", reason: "the pull request lists no files" };
  }
  if (!kept.length && excluded.length) {
    return {
      ...result,
      decision: "out-of-scope",
      reason: `every file is in an unsupported tree (${platforms.join(", ")}) or is a lockfile`,
    };
  }
  if (!kept.length) {
    return {
      ...result,
      decision: "unknown",
      reason: "every file is a lockfile",
    };
  }
  if (excluded.length) {
    return {
      ...result,
      decision: "in-scope",
      reason: `${excluded.length} file(s) are in an unsupported tree; leave them out of the port`,
    };
  }
  return { ...result, decision: "in-scope", reason: "no file is in an unsupported tree" };
}

/**
 * Read a pull request's changed paths from a JSON file: either an array of
 * paths, an array of `{path}` objects, or an object with such an array under
 * `files`.
 * @param {string} path
 * @returns {string[]}
 */
export function pathsFromFile(path) {
  const data = JSON.parse(readFileSync(path, "utf8"));
  const files = Array.isArray(data) ? data : data?.files;
  if (!Array.isArray(files)) {
    throw new Error(`${path} must hold an array of files, or an object with a files array`);
  }
  return files
    .map((file) => (typeof file === "string" ? file : file?.path))
    .filter((file) => typeof file === "string" && file.trim())
    .map((file) => file.trim());
}

/**
 * Run git log and parse it.
 * @param {string} range
 * @returns {{sha: string, date: string, subject: string, body: string}[]}
 */
export function readCommits(range = "HEAD") {
  const raw = execFileSync(
    "git",
    ["log", "--date=short", "--format=%H%x1f%ad%x1f%s%x1f%b%x1e", range],
    { encoding: "utf8", maxBuffer: 256 * 1024 * 1024 },
  );
  return parseLog(raw);
}

function ghJson(args) {
  const output = execFileSync("gh", args, {
    encoding: "utf8",
    maxBuffer: 32 * 1024 * 1024,
  });
  return JSON.parse(output);
}

function fetchPullRequest(ref) {
  const { owner, repo, number } = splitRef(ref);
  const data = ghJson([
    "pr",
    "view",
    String(number),
    "--repo",
    `${owner}/${repo}`,
    "--json",
    "files,title,url",
  ]);
  return {
    title: data.title,
    url: data.url,
    paths: (data.files || []).map((file) => file.path).filter(Boolean),
  };
}

function fetchIssue(repo, number) {
  return ghJson([
    "issue",
    "view",
    String(number),
    "--repo",
    repo,
    "--json",
    "body,title",
  ]);
}

function formatExcluded(excluded, limit = 10) {
  const lines = [`left out: ${excluded.slice(0, limit).map((item) => item.path).join(", ")}`];
  if (excluded.length > limit) {
    lines[0] += `, and ${excluded.length - limit} more`;
  }
  return lines;
}

function formatScopeLines(result) {
  const lines = [`scope:    ${result.decision} — ${result.reason}`];
  if (result.excluded.length) lines.push(...formatExcluded(result.excluded));
  return lines;
}

export function parseArgs(argv) {
  const opts = {
    command: null,
    target: null,
    range: "HEAD",
    upstream: DEFAULT_UPSTREAM,
    repo: process.env.GITHUB_REPOSITORY || null,
    input: null,
    format: "text",
    help: false,
  };
  const takesValue = new Set(["--range", "--upstream", "--repo", "--input", "--format"]);
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === "-h" || arg === "--help") {
      opts.help = true;
    } else if (takesValue.has(arg)) {
      const value = argv[++i];
      if (!value) throw new Error(`${arg} requires a value`);
      if (arg === "--range") opts.range = value;
      if (arg === "--upstream") {
        if (!REPO_PATTERN.test(value)) throw new Error("--upstream must be owner/name");
        opts.upstream = value;
      }
      if (arg === "--repo") {
        if (!REPO_PATTERN.test(value)) throw new Error("--repo must be owner/name");
        opts.repo = value;
      }
      if (arg === "--input") opts.input = value;
      if (arg === "--format") {
        if (value !== "text" && value !== "json") {
          throw new Error("--format must be text or json");
        }
        opts.format = value;
      }
    } else if (arg.startsWith("-")) {
      throw new Error(`unknown option: ${arg}`);
    } else if (!opts.command) {
      opts.command = arg;
    } else if (!opts.target) {
      opts.target = arg;
    } else {
      throw new Error(`unexpected argument: ${arg}`);
    }
  }
  return opts;
}

export function main(argv = process.argv.slice(2)) {
  const opts = parseArgs(argv);
  if (opts.help || !opts.command) {
    process.stdout.write(USAGE);
    return opts.help ? 0 : 2;
  }

  if (opts.command === "list") {
    const prefix = `${opts.upstream.toLowerCase()}#`;
    const rows = listRows(indexCommits(readCommits(opts.range))).filter((row) =>
      row.ref.startsWith(prefix),
    );
    if (opts.format === "json") {
      process.stdout.write(`${JSON.stringify(rows, null, 2)}\n`);
    } else if (!rows.length) {
      process.stdout.write(`No commit cites a pull request from ${opts.upstream}.\n`);
    } else {
      const width = Math.max(...rows.map((row) => row.sha.length));
      const lines = rows.map(
        (row) =>
          `${row.ref.padEnd(32)} ${row.sha.padEnd(width)} ${row.date}  ${row.subject}\n`,
      );
      process.stdout.write(lines.join(""));
    }
    return 0;
  }

  if (opts.command === "check") {
    if (!opts.target) throw new Error("check needs an upstream pull request reference");
    const ref = normalizeRef(opts.target);
    const entries = indexCommits(readCommits(opts.range)).get(ref) || [];
    if (!entries.length) {
      process.stdout.write(`no commit cites ${ref}\n`);
      return 1;
    }
    const lines = [`${ref} is cited by ${entries.length} commit(s):\n`];
    for (const entry of entries) {
      lines.push(`  ${entry.sha} ${entry.date}  ${entry.subject}\n`);
    }
    process.stdout.write(lines.join(""));
    return 0;
  }

  if (opts.command === "scope") {
    if (!opts.target) throw new Error("scope needs an upstream pull request reference");
    const ref = normalizeRef(opts.target);
    const paths = opts.input
      ? pathsFromFile(opts.input)
      : fetchPullRequest(ref).paths;
    const result = judgeScope(paths, readForkScope().unsupportedPlatforms);
    if (opts.format === "json") {
      process.stdout.write(`${JSON.stringify({ ref, ...result }, null, 2)}\n`);
    } else {
      process.stdout.write([`upstream: ${ref}`, ...formatScopeLines(result)].join("\n") + "\n");
    }
    if (result.decision === "out-of-scope") return 1;
    if (result.decision === "unknown") return 3;
    return 0;
  }

  if (opts.command === "triage") {
    if (!opts.target) throw new Error("triage needs an issue number");
    const issueNumber = Number(opts.target);
    if (!Number.isInteger(issueNumber) || issueNumber <= 0) {
      throw new Error(`not an issue number: ${opts.target}`);
    }
    const repo = opts.repo || DEFAULT_REPO;
    const issue = fetchIssue(repo, issueNumber);
    const ref = parseUpstreamRef(issue.body, opts.upstream);
    if (!ref) {
      throw new Error(`issue #${issueNumber} does not name an upstream pull request`);
    }
    const pullRequest = fetchPullRequest(ref);
    const result = judgeScope(pullRequest.paths, readForkScope().unsupportedPlatforms);
    const cited = indexCommits(readCommits(opts.range)).get(ref) || [];

    const lines = [
      `issue:    #${issueNumber}  ${issue.title}`,
      `upstream: ${ref}  ${pullRequest.title}`,
      ...formatScopeLines(result),
    ];
    if (cited.length) {
      lines.push(`ported:   yes, by ${cited.length} commit(s)`);
      for (const entry of cited) {
        lines.push(`          ${entry.sha} ${entry.date}  ${entry.subject}`);
      }
    } else {
      lines.push("ported:   no commit cites it");
    }
    let remaining;
    if (result.decision === "out-of-scope") {
      remaining = false;
      lines.push(
        "next:     close the issue as not planned; the watch does not file the pull request again",
      );
    } else if (cited.length) {
      remaining = false;
      lines.push("next:     check that the port covers the whole change, then close the issue");
    } else {
      remaining = true;
      lines.push("next:     port the change, or close the issue as not planned");
    }
    process.stdout.write(`${lines.join("\n")}\n`);
    return remaining ? 0 : 1;
  }

  throw new Error(`unknown command: ${opts.command}`);
}

const isMain =
  process.argv[1] &&
  import.meta.url === pathToFileURL(process.argv[1]).href;

if (isMain) {
  try {
    process.exitCode = main();
  } catch (err) {
    console.error(err instanceof Error ? err.message : String(err));
    process.exitCode = EXIT_ERROR;
  }
}
