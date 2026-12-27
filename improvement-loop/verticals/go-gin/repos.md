# Go / Gin Vertical - Repo Selection (Step 0)

The repo-selection deliverable (manifesto §1 + §7): the one
manual judgment gate the bootstrap does NOT automate. Method:
[`../../docs/scenarios/sourcing-runbook.md`](../../docs/scenarios/sourcing-runbook.md).

> **The SET is 4 repos, firm** (manifesto §7.0): `1 framework + 1 big + 2 medium`
> (or `2 big + 2 medium` when the framework is too small/memorized). Each slot carries a
> same-type backup; a swap is the LAST resort.

## The firm 4-repo set

| Slot | Repo | Central target |
|---|---|---|
| framework | | |
| big | | |
| medium 1 | `Tencent/WeKnora` | `modelRepository.GetByID`: a storage query under 25 handler files, whose name a dozen other repositories share |
| medium 2 | | |

The outcome of a repo is the loop's to determine, not this file's: no repo is labelled a win,
a pillar, or win-eligible before a real test has run (`decision-errors.md` - the WIN-VIABLE
label that eight repos carried into Loop 3 before dying there).

## Results

`Tencent/WeKnora`, 2026-12-27, two runs per arm at 480 s. Without Sense: 0.48, 0.48. With it: 0.76, 0.52 (first
pair) and 0.56, 0.72 (second pair, after two fixes). 0.64 against 0.48 each time, +0.16: not a win. Counting any
correct mention of an endpoint: 0.70 without, 0.76 then 0.84 with. The index links all 25 handler files to the query; one
`sense_blast` answer has room for 50 of some 240 callers.

## Freeze plan (at clone time)

`PINNED_COMMITS.json` (this folder): for each repo `git ls-remote <url> HEAD` -> pin the
SHA, then `bash bench/bootstrap/provision.sh` clones both arms and strips any
anti-LLM banner from BOTH (fairness, manifesto §3).

## Screened, not chosen yet

`QuantumNous/new-api` passes `screen.py` as medium too (2026-12-27). Its `AGENTS.md` and `CLAUDE.md` tell
an agent how to work, so strip them from both arms before using it. WeKnora came first because its
handlers reach storage through service and repository interfaces, and its only such file is `cli/AGENTS.md`, for the
command-line client. No Gin
application found so far reaches the big slot's 4,000 files.
