# Scan speed

How long a scan takes, and the proof that making it faster changed no answer.

## The numbers

Measured 2026-12-28 on an 8-core Mac, warm disk, no embeddings, best of three.
"Before" is v1.26.0 plus the link fixes of #399.

| Repo | Files indexed | First scan before | after | Nothing changed before | after | Peak memory before | after |
|---|---|---|---|---|---|---|---|
| cake_wallet (Dart) | 1,925 | 4.3 s | 2.9 s | 1.0 s | 0.4 s | 0.5 GB | 0.5 GB |
| zed (Rust) | 1,836 | 18.4 s | 10.4 s | 1.2 s | 0.7 s | 0.9 GB | 0.9 GB |
| discourse (Ruby) | 12,388 | 21.9 s | 14.3 s | 1.4 s | 1.3 s | 1.3 GB | 1.3 GB |
| twenty (TypeScript) | 45,632 | 40.1 s | 20.2 s | 6.1 s | 3.6 s | 1.7 GB | 1.7 GB |
| apple-browsers (Swift) | 9,169 | 51.2 s | 25.5 s | 20.7 s | 2.2 s | 5.0 GB | 2.5 GB |

Embeddings were measured once, on cake_wallet: 143 s for 16,555 symbols, on
top of the scan. Nothing here changes that.

## The proof

`bench/lib/scan_oracle.py dump` writes every file, symbol, link, call type,
stored reference and meta row of an index, sorted, with row ids replaced by
path and qualified name. The dump of each of the five repos is the same bytes
before and after. The search table is not in the dump: on cake_wallet its row
count, three queries with their ranking, and SQLite's own integrity check
match.

Two things the dump leaves out because they differ between any two scans:
the time of the scan, and the order of the links kept per file, which some
extractors emit in map order.

## Where the time went

| Change | What it cost before |
|---|---|
| Co-change pairs only for files that changed three times | A one-commit clone paired every file with every other: 18 s and 2.7 GB on apple-browsers, on every scan |
| Search table and four symbol indexes built after a first scan | Half of the write on twenty |
| One read of the tree for whole-file passes (TypeScript, Rust), one walk for names | About nine walks a file on TypeScript |
| No row id read back for each link written | A query per link |
| A Rust file's crate found without a path call per crate | 2.5 s of zed's linking |
| Ruby test bodies walked down, not climbed | 4 s on discourse |
| Ignore rules matched without building strings | 2 of 2.3 s listing twenty's files |

## What did not work

- **A cursor over the tree** in place of asking each node for its children:
  slower, 102 against 69 CPU seconds on discourse. It visits the unnamed
  nodes too, and each visit is a call into C.
- **A second stat per file** was never the cost the profile showed. On
  macOS the profiler charges samples to system calls: it showed 26 s in
  `open` on a scan with 6 s of system time in all.
- **A larger page cache, another garbage collector setting, link indexes
  built late**: no gain, or under half a second.

## Still slow

- A scan with nothing changed takes 3.6 s on twenty and 2.2 s on
  apple-browsers. What is left is the summary, built again each time (1.1 s
  on apple-browsers), a second walk of the tree for `.gitignore` files, and
  reading every file to hash it.
- Writing links is one insert each, 4 to 9 s on the larger repos.
- The `internal/scan` tests take 183 s here the way CI runs them, from 242 s.

## Run it again

```
python3 improvement-loop/bench/lib/scan_oracle.py time bin/sense <repo> 3
python3 improvement-loop/bench/lib/scan_oracle.py dump <repo>/.sense/index.db out.txt
```

Scan a copy of the repo, never a bench baseline.
