#!/usr/bin/env python3
"""Seam-hunt helper v3 - the scout step of the per-repo vertical loop (manifesto §8.3).

The win pattern (calibrated on chatwoot/lobsters/discourse, carried to Django) is
NOT binary grep-invisibility. It is two things together:
  1. SCATTER   - the structural impact set spans many non-test dirs (no single
                 `ls` enumerates it).
  2. GREP-NOISE - the contract token is low-precision: grepping it repo-wide
                 returns far more files than the actual structural callers, so a
                 baseline cannot cleanly enumerate the set by text search.

A no-win is: few dirs (colocated), OR a clean high-precision token (grep nails
the set), OR no callers resolved at all (resolver gap).

Reports, per contract symbol:
  caller_files, non-test caller DIRS (scatter), grep-hit files repo-wide,
  PRECISION = caller_files / grep_hit_files (LOWER = more grep-hostile = better).

With --propose it also emits a CANDIDATE gold skeleton (the lift carry-forward
item asked for): the scattered dependent set ranked one-per-dir, ready for the
human to curate, fill `relation:`, prune to ~16 heterogeneous non-obvious deps,
and trim each `match` to a unique suffix. The proposal is ADVISORY; it never
authors the scenario (Loop B stays human-anchored - docs/goal.md).

Language is auto-detected from the clone (Ruby/Rails or Python/Django); override
with --lang. The Ruby computation (grep roots, test/non-app filters, scatter) is
unchanged from v2; the header line now also prints the resolved lang.

Ambiguous central symbols (re-exported / name-collision across apps, e.g.
Django's ProductVariant in both graphql types and product/models.py) need
--file to disambiguate - the same hint the MCP blast/graph tools return
([[project_sense_blast_file_disambiguation]]). Pass the gold's contract_file.

Usage:
  python3 bench/lib/seam_hunt.py <clone_dir> <Symbol> [token] \
      [--hops N] [--conf F] [--lang ruby|python|auto] [--file PATH] [--propose]
"""
import json, os, subprocess, sys, collections

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from mcp_probe import probe  # noqa: E402

SENSE_BIN = os.environ.get("SENSE_BIN", os.path.expanduser("~/.local/bin/sense"))

# Per-language scout config. Adding a stack = adding a row here. The Ruby row
# reproduces v2 exactly (grep roots app+lib, spec/test as tests, db/config as
# non-app), so existing Rails scouting is unchanged.
LANGS = {
    "ruby": {
        "include": "*.rb",
        "grep_roots": ["app", "lib"],
        "exclude_dirs": [],
        # f is a path relative to the clone root.
        "is_test": lambda f: f.startswith("spec/") or "/spec/" in f
        or f.startswith("test/") or "/test/" in f,
        "nonapp": lambda f: f.startswith("db/") or f.startswith("config/"),
    },
    "php": {
        "include": "*.php",
        "grep_roots": ["."],
        "exclude_dirs": [".git", "vendor", "node_modules", "storage", "public",
                         "bootstrap"],
        "is_test": lambda f: f.startswith("tests/") or "/tests/" in f
        or os.path.basename(f).endswith("Test.php")
        or os.path.basename(f).endswith("TestCase.php"),
        "nonapp": lambda f: f.startswith("database/") or "/migrations/" in f
        or f.startswith("config/") or "/config/" in f
        or f.startswith("docs/") or "/docs/" in f,
    },
    "csharp": {
        "include": "*.cs",
        "grep_roots": ["."],
        "exclude_dirs": [".git", "bin", "obj", "packages", "node_modules"],
        "is_test": lambda f: f.startswith("test/") or "/test/" in f
        or "/tests/" in f or ".Tests/" in f or ".Test/" in f
        or os.path.basename(f).endswith("Tests.cs")
        or os.path.basename(f).endswith("Test.cs"),
        "nonapp": lambda f: "/Migrations/" in f or f.startswith("docs/")
        or "/docs/" in f,
    },
    "python": {
        "include": "*.py",
        "grep_roots": ["."],
        "exclude_dirs": [".git", ".venv", "venv", "node_modules", "build", "dist"],
        "is_test": lambda f: f.startswith("tests/") or "/tests/" in f
        or os.path.basename(f).startswith("test_") or f.endswith("_test.py")
        or "conftest" in os.path.basename(f) or "/testing/" in f,
        "nonapp": lambda f: "/migrations/" in f or f.startswith("docs/")
        or "/docs/" in f or os.path.basename(f) in ("setup.py", "conftest.py"),
    },
    "typescript": {
        "include": "*.ts",
        "grep_roots": ["."],
        "exclude_dirs": [".git", "node_modules", "dist", "build", "coverage",
                         ".next", ".nx"],
        "is_test": lambda f: f.endswith(".spec.ts") or f.endswith(".test.ts")
        or f.endswith(".e2e-spec.ts") or f.startswith("test/") or "/test/" in f
        or "/__tests__/" in f or "/e2e/" in f,
        "nonapp": lambda f: "/migrations/" in f or f.startswith("docs/")
        or "/docs/" in f or f.endswith(".d.ts"),
    },
    "rust": {
        "include": "*.rs",
        "grep_roots": ["."],
        "exclude_dirs": [".git", "target", "node_modules"],
        "is_test": lambda f: f.startswith("tests/") or "/tests/" in f
        or f.startswith("benches/") or "/benches/" in f
        or f.endswith("_test.rs") or f.endswith("_tests.rs")
        or os.path.basename(f) == "tests.rs",
        "nonapp": lambda f: "/migrations/" in f or f.startswith("docs/")
        or "/docs/" in f or f.startswith("examples/") or "/examples/" in f
        or os.path.basename(f) == "build.rs",
    },
    "swift": {
        "include": "*.swift",
        "grep_roots": ["."],
        "exclude_dirs": [".git", ".build", "DerivedData", "Pods", "Carthage",
                         "node_modules"],
        # Xcode names a test target after the app (DuckDuckGoTests/), so the
        # directory is matched by its ending.
        "is_test": lambda f: f.endswith(("Tests.swift", "Test.swift"))
        or any(d.endswith(("Tests", "TestingUtils", "TestUtils", "Mocks"))
               for d in f.split("/")[:-1]),
        "nonapp": lambda f: f.startswith("docs/") or "/docs/" in f
        or os.path.basename(f) == "Package.swift",
    },
}


def run(cmd, cwd):
    return subprocess.run(cmd, cwd=cwd, capture_output=True, text=True)


def is_swift_app(clone):
    """An Xcode or SwiftPM project whose main language is Swift. Kotlin and
    TypeScript apps carry a small Xcode project too, so the marker alone is not
    enough."""
    files = run(["git", "ls-files"], clone).stdout.splitlines()
    if not any(f.endswith((".xcodeproj/project.pbxproj", "Package.swift"))
               for f in files):
        return False
    count = collections.Counter(os.path.splitext(f)[1] for f in files)
    return count[".swift"] > max(count[e] for e in (
        ".rb", ".php", ".py", ".cs", ".ts", ".tsx", ".js", ".rs", ".kt", ".java", ".go"))


def detect_lang(clone):
    """Marker-file first (cheap, unambiguous), then a *.py-vs-*.rb file count.

    Returns "" when nothing matches, and the caller halts on that. It used to
    return "ruby" for any unknown tree, which is the worst possible failure for
    this script: on a C# clone it grepped '*.rb' under app/ and lib/, found
    nothing, and printed PRECISION=0.00 for every anchor - and 0.00 is the BEST
    value the ranking law knows, so a broken run reported an ideal profile
    rather than an error. Measured on bitwarden-server, where ICurrentContext
    sits in 256 .cs files and profiled as 0 callers / 0 hits / 0.00.
    """
    # Before the Gemfile: an iOS app carries one for fastlane, and reading it as
    # Ruby printed PRECISION=0.00 for a Swift repo.
    if is_swift_app(clone):
        return "swift"
    if os.path.exists(os.path.join(clone, "Gemfile")):
        return "ruby"
    if any(os.path.exists(os.path.join(clone, m)) for m in
           ("composer.json", "artisan")):
        return "php"
    if any(os.path.exists(os.path.join(clone, m)) for m in
           ("manage.py", "pyproject.toml", "setup.py", "setup.cfg")):
        return "python"
    if any(os.path.exists(os.path.join(clone, m)) for m in
           ("Directory.Build.props", "Directory.Packages.props", "global.json")):
        return "csharp"
    if os.path.exists(os.path.join(clone, "package.json")) and run(
            ["bash", "-c", "git ls-files '*.ts' | head -1"], clone).stdout.strip():
        return "typescript"
    # After every other marker, so no repo that profiled before changes language.
    if os.path.exists(os.path.join(clone, "Cargo.toml")):
        return "rust"
    rb = run(["bash", "-c", "git ls-files '*.rb' | head -1"], clone).stdout.strip()
    py = run(["bash", "-c", "git ls-files '*.py' | head -1"], clone).stdout.strip()
    cs = run(["bash", "-c", "git ls-files '*.csproj' '*.sln' '*.slnx' | head -1"],
             clone).stdout.strip()
    if rb:
        return "ruby"
    if py:
        return "python"
    if cs:
        return "csharp"
    return ""


def sense_call(clone, tool, args):
    """One Sense tool over MCP. Never the CLI - campaign-laws, MCP IS THE ONLY SURFACE."""
    results, _ = probe(clone, [{"name": tool, "arguments": args}], SENSE_BIN)
    return json.loads(results[0][1]) if results else {}


def collect_holders(clone, symbol, file_hint):
    """Files that DEPEND on the symbol without calling it: composition holders,
    subclasses, includes. Read straight off the same blast payload.

    Reported beside PRECISION and deliberately NOT folded into it. Injection is
    the dominant seam in C#: ICurrentContext has 0 callers and 108 composers, so
    the caller-only view calls a 108-dependent hub a resolver gap. But the same
    keys are populated in Ruby too - 25 rows on mastodon/Status, 54 on
    discourse/Topic - so adding them to the numerator would move PRECISION on
    the vertical the ranking law was calibrated against, where 0.078 preceded a
    +1.00 cell. A second figure answers the C# question without rewriting a
    banked one.
    """
    args = {"symbol": symbol}
    if file_hint:
        args["file"] = file_hint
    holders = {}
    try:
        d = sense_call(clone, "sense_blast", args)
    except Exception:
        return holders
    for key in ("affected_via_composition", "affected_subclasses",
                "affected_via_includes"):
        for c in d.get(key) or []:
            f = c.get("file")
            if f:
                holders.setdefault(f, set()).add(c.get("relation") or key)
    return holders


def collect_callers(clone, symbol, conf, hops, file_hint):
    """Union of blast direct/indirect callers and 2-deep graph callers.

    `conf`/`hops` are passed only when the caller set them: unset means the MCP
    defaults, which are what the benched agent actually gets.
    """
    base = {"symbol": symbol}
    if file_hint:
        base["file"] = file_hint
    callers = {}  # file -> set(caller symbols)
    blast_args = dict(base)
    if conf is not None:
        blast_args["min_confidence"] = float(conf)
    if hops is not None:
        blast_args["max_hops"] = int(hops)
    try:
        d = sense_call(clone, "sense_blast", blast_args)
        for key in ("direct_callers", "indirect_callers"):
            for c in d.get(key, []):
                f = c.get("file")
                if f:
                    callers.setdefault(f, set()).add(c.get("symbol"))
    except Exception as e:
        print(f"[blast parse err] {e}", file=sys.stderr)
    try:
        d = sense_call(clone, "sense_graph", dict(base, direction="callers", depth=2))
        for c in d.get("edges", {}).get("called_by", []):
            f = c.get("file")
            if f:
                callers.setdefault(f, set()).add(c.get("symbol"))
    except Exception as e:
        print(f"[graph parse err] {e}", file=sys.stderr)
    return callers


def grep_precision(clone, cfg, token, is_test):
    """Repo-wide grep-hit files for the token (app code only) - the noise gauge."""
    cmd = ["grep", "-rlw", "--include=" + cfg["include"]]
    for d in cfg["exclude_dirs"]:
        cmd.append("--exclude-dir=" + d)
    cmd += [token] + cfg["grep_roots"]
    gh = run(cmd, clone)
    return [x for x in gh.stdout.splitlines()
            if x and not is_test(x.lstrip("./"))]


def propose_gold(symbol, app_callers):
    """Emit a CANDIDATE gold skeleton: one dependent per dir first (max scatter),
    then the rest, each ready for the human to curate + fill `relation:`."""
    print("\n# ---- CANDIDATE gold skeleton (ADVISORY - curate before benching) ----")
    print("# Prune to ~16 heterogeneous, NON-OBVIOUS, scattered deps (manifesto §4).")
    print("# Fill each relation:, trim each match: to a UNIQUE file suffix, and")
    print("# verify uniqueness with `git ls-files | grep -c <suffix>`. The model")
    print("# drafts this into <repo>.yaml; the human reviews (Loop B is human-anchored).")
    print("gold:")
    print(f"  - {{id: contract, group: contract, match: [TODO-contract-file], "
          f"relation: \"{symbol}, the central abstraction under change\"}}")
    # one representative file per dir first, so the skeleton leads with scatter
    seen_dirs, ordered = set(), []
    for f in sorted(app_callers, key=lambda f: (os.path.dirname(f), f)):
        d = os.path.dirname(f)
        if d not in seen_dirs:
            seen_dirs.add(d)
            ordered.append(f)
    ordered += [f for f in sorted(app_callers) if f not in ordered]
    for f in ordered:
        segs = f.split("/")
        suffix = "/".join(segs[-2:]) if len(segs) >= 2 else f
        base = os.path.splitext(os.path.basename(f))[0]
        parent = segs[-2] if len(segs) >= 2 else "dep"
        did = f"dep:{parent}-{base}".replace("_", "-")
        syms = ", ".join(sorted(s for s in app_callers[f] if s))[:80]
        print(f"  - {{id: {did}, group: dependents, match: [{suffix}], "
              f"relation: \"TODO - {syms or symbol} reaches {symbol} how?\"}}")
    print("# ---- end candidate (do NOT paste verbatim; it is a starting point) ----")


def main():
    args = sys.argv[1:]
    if len(args) < 2:
        print(__doc__)
        sys.exit("usage: seam_hunt.py <clone_dir> <Symbol> [token] "
                 "[--hops N] [--conf F] [--lang L] [--propose]")
    clone = args[0]
    symbol = args[1]
    rest = args[2:]
    token = None
    hops = None   # unset = the MCP default, i.e. what the agent gets
    conf = None
    lang = "auto"
    file_hint = None
    propose = False
    i = 0
    while i < len(rest):
        if rest[i] == "--hops":
            hops = rest[i + 1]; i += 2
        elif rest[i] == "--conf":
            conf = rest[i + 1]; i += 2
        elif rest[i] == "--lang":
            lang = rest[i + 1]; i += 2
        elif rest[i] == "--file":
            file_hint = rest[i + 1]; i += 2
        elif rest[i] == "--propose":
            propose = True; i += 1
        else:
            token = rest[i]; i += 1
    if token is None:
        token = symbol.split("#")[-1].split(".")[-1].split("::")[-1]
    if lang == "auto":
        lang = detect_lang(clone)
    cfg = LANGS.get(lang)
    if not cfg:
        if not lang:
            sys.exit("could not detect the language of this clone. Pass --lang "
                     f"explicitly (known: {', '.join(LANGS)}), or add a row to "
                     "LANGS. Guessing here reports a perfect PRECISION for every "
                     "anchor instead of an error.")
        sys.exit(f"unknown --lang '{lang}' (known: {', '.join(LANGS)})")

    callers = collect_callers(clone, symbol, conf, hops, file_hint)
    is_test = cfg["is_test"]
    is_app = lambda f: not (is_test(f) or cfg["nonapp"](f))
    app_callers = {f: s for f, s in callers.items() if is_app(f)}
    dirs = collections.Counter(os.path.dirname(f) for f in app_callers)

    holders = collect_holders(clone, symbol, file_hint)
    app_holders = {f: v for f, v in holders.items() if is_app(f)}
    grep_files = grep_precision(clone, cfg, token, is_test)
    grep_n = len(grep_files)
    prec = (len(app_callers) / grep_n) if grep_n else 0.0

    shown = f"hops={hops or 'mcp-default'}, conf={conf or 'mcp-default'}"
    print(f"=== {symbol}  (lang={lang}, token='{token}', {shown}) ===")
    print(f"  app caller files : {len(app_callers)}   (total incl test/non-app: {len(callers)})")
    print(f"  SCATTER (dirs)   : {len(dirs)}   -> {dict(dirs.most_common(8))}")
    print(f"  GREP-NOISE       : '{token}' in {grep_n} app files   PRECISION={prec:.2f}  (lower=grep-hostile)")
    print(f"  HOLDERS (no call): {len(app_holders)} app files compose/inherit/include it")
    verdict = []
    if len(dirs) >= 5:
        verdict.append("SCATTERED")
    else:
        verdict.append(f"colocated({len(dirs)}dir)")
    if grep_n and prec <= 0.5:
        verdict.append("GREP-NOISY")
    elif grep_n:
        verdict.append("grep-clean")
    if not app_callers and not app_holders:
        verdict.append("RESOLVER-GAP?")
    elif not app_callers:
        # Not a gap: the dependents are holders, which is what injection looks
        # like. Saying RESOLVER-GAP here sent a phase agent hunting a product
        # bug that did not exist.
        verdict.append(f"HELD-NOT-CALLED({len(app_holders)})")
    print(f"  VERDICT          : {' + '.join(verdict)}")
    if app_holders and not app_callers:
        print(f"  --- app holders ---")
        for f in sorted(app_holders):
            print(f"    {f}  <- {', '.join(sorted(app_holders[f]))[:70]}")
    print(f"  --- app callers ---")
    for f in sorted(app_callers):
        print(f"    {f}  <- {', '.join(sorted(s for s in app_callers[f] if s))[:70]}")

    if propose:
        propose_gold(symbol, app_callers)


if __name__ == "__main__":
    main()
