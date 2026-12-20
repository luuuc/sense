# rust-axum - STATUS (auto-rendered)

> AUTO-RENDERED 2026-12-20 11:54 GMT by `bench/lib/render-status.sh rust-axum`.
> Do not edit by hand; do not use for loop decisions (write-only law, `ledger.md`).
> Position is authoritative ON DISK: the results tree, `repos.md`, `LEDGER.md`.

## Loop position (`.loop-state.json`)

| repo | phase | verdict on disk |
|---|---|---|
| synctv | harvest | - (no agent at this phase) |

Resume - run the line for the repo you are taking:
- `VERTICAL=rust-axum bash bench/drivers/vertical-loop.sh synctv`

## Cycle 2: cross-model boards (`.cycle2-state.json`, `reports/`)

_no cycle 2 run yet. Eligible cells:_ `bash bench/drivers/cycle2-board.sh --eligible`

## Banked cells (`verticals/rust-axum/banked.jsonl`)

| repo | verdict | overall Δ | best group | runs | scenario |
|---|---|---|---|---|---|
| synctv | WIN | +0.42 | dependents +0.54 | 2/2 | `ae36a004cf2e3853` |

_Rows are re-derivable from the results tree: `banked.py rebuild verticals/<key>`._

## Results cells on disk (`verticals/rust-axum/results`)

- `claude-opus-5/ae36a004cf2e3853/baseline/synctv` - 2 run(s)
- `claude-opus-5/ae36a004cf2e3853/sense/synctv` - 2 run(s)
- `claude-opus-5/minibench/3c73ece8f711c13e/baseline/synctv` - 1 run(s)
- `claude-opus-5/minibench/3c73ece8f711c13e/sense/synctv` - 1 run(s)
- `claude-opus-5/minibench/5e602b49aabb889e/baseline/synctv` - 1 run(s)
- `claude-opus-5/minibench/5e602b49aabb889e/sense/synctv` - 1 run(s)
- `claude-opus-5/minibench/a8052b2b03732edb/baseline/synctv` - 1 run(s)
- `claude-opus-5/minibench/a8052b2b03732edb/sense/synctv` - 1 run(s)
- `claude-opus-5/minibench/a9a98c7799ca1119/baseline/synctv` - 1 run(s)
- `claude-opus-5/minibench/a9a98c7799ca1119/sense/synctv` - 1 run(s)
- `claude-opus-5/minibench/dcbf8d71aa8a9299/baseline/synctv` - 2 run(s)
- `claude-opus-5/minibench/dcbf8d71aa8a9299/sense/synctv` - 2 run(s)
- `claude-opus-5/validation/8fd226f7b473f6da/baseline/synctv` - 1 run(s)
- `claude-opus-5/validation/8fd226f7b473f6da/sense/synctv` - 1 run(s)
- `claude-opus-5/validation/ae36a004cf2e3853/baseline/synctv` - 1 run(s)
- `claude-opus-5/validation/ae36a004cf2e3853/sense/synctv` - 1 run(s)

## Ledger

- latest entry: 2026-12-20 | ruling/dirty-clone-guard | the headline runner now deletes what an arm leaves in the clone; contaminated cells are not re-gold input
- full narrative: `LEDGER.md` (this folder)
- decision-errors intake: 0 open incident(s) (`../../docs/decision-errors.md`)

## Slate

- `repos.md` (this folder) - admitted repos, pins, and per-candidate verdicts
