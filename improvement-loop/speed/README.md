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
top of the scan. Nothing in this table changes that; see Embedding below.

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

## A second pass

Measured 2026-12-29 on the same Mac and the same five copies. Two other
programs held two cores that day, so every time is higher than in the table
above: compare a row's before with its after, not with that table. Runs
alternate between the two builds; a wall time is the best of three, a CPU
time is one run. The dump of all five repos is the same
bytes before and after each change.

| Change | Repo | First scan before | after | CPU before | after | Peak memory before | after |
|---|---|---|---|---|---|---|---|
| One compressor for the stored references, used again for each file | twenty | 23.2 s | 20.8 s | 94 s | 77 s | 1.7 GB | 1.3 GB |
| | discourse | 16.7 s | 16.1 s | 63 s | 59 s | 1.4 GB | 1.3 GB |
| | apple-browsers | 29.6 s | 28.7 s | 95 s | 87 s | 2.5 GB | 2.2 GB |
| | zed, cake_wallet | no change | | | | | |
| Ruby: the local names of a test body found in one walk, not three | discourse | 14.8 s | 13.6 s | 51 s | 45 s | 1.3 GB | 1.2 GB |
| Swift: one read of the tree for the whole-file passes, not six | apple-browsers | 26.9 s | 23.8 s | 80 s | 65 s | 2.3 GB | 2.3 GB |

A new compressor allocates 1.08 MB before it compresses anything, and the
references of a file on twenty compress to 300 bytes on average. Twenty has
the most files (45,632), so it gains the most.

The Ruby change was measured with `-cpuprofile` on discourse:
`collectLocalNames` went from 6.33 to 1.87 CPU seconds. Its dump was also
compared on mastodon, which has 6,552 nested `context` and `describe` lines.

The Swift change, the same way on apple-browsers: the whole-file passes went
from 20.3 to 6.6 CPU seconds, and Swift extraction from 29.9 to 14.8, against
10 to 11 for the parse. Its dump was also compared on icecubesapp.

A scan that wrote nothing keeps `summary.md` when a build would give the same
one: no update pending, the file there, the same commit, project description,
token budget and version of Sense. Nothing changed, best of four:

| Repo | before | after |
|---|---|---|
| apple-browsers | 2.28 s | 1.15 s |
| discourse | 1.37 s | 0.73 s |
| twenty | 3.78 s | 3.16 s |

This one adds a row to the dump, `summary_sources` in the meta table, and
nothing else.

The ignore rules of one nested `.gitignore` are skipped together for a path
outside its folder; before, each rule was asked in turn. Twenty has 794 rules
in 41 files. Matching every path of twenty went from 816 to 356 ms, and a
scan with nothing changed from 3.15 to 2.61 s. Both ways give the same answer
for every path of seven repos, ignored folders included (130,560 paths, each
asked as a file and as a folder). The rules are still read in a walk of their
own (0.45 s on twenty): a folder's entries come in name order, so its
`.gitignore` can come after a subfolder it rules on.

All of the above together, main against the branch, best of three:

| Repo | First scan before | after | Nothing changed before | after | Peak memory before | after |
|---|---|---|---|---|---|---|
| cake_wallet | 3.7 s | 3.5 s | 0.5 s | 0.3 s | 0.5 GB | 0.5 GB |
| zed | 12.8 s | 12.4 s | 0.8 s | 0.3 s | 0.9 GB | 0.9 GB |
| discourse | 17.9 s | 16.1 s | 1.5 s | 0.7 s | 1.3 GB | 1.1 GB |
| twenty | 22.0 s | 19.1 s | 3.9 s | 2.6 s | 1.7 GB | 1.4 GB |
| apple-browsers | 32.2 s | 26.7 s | 2.8 s | 1.3 s | 2.3 GB | 2.4 GB |

## Embedding

Embedding changes answers, so its proof is not the dump. Measured 2026-12-29,
`sense scan -embed` from nothing:

| Repo | Symbols | Before | After | CPU before | after | Peak memory before | after |
|---|---|---|---|---|---|---|---|
| cake_wallet (Dart) | 16,555 | 207 s | 64 s | 1,285 s | 420 s | 4.7 GB | 4.3 GB |
| mastodon (Ruby) | 17,571 | 232 s | 77 s | 1,535 s | 492 s | 4.8 GB | 3.7 GB |
| icecubesapp (Swift) | 2,513 | 30 s | 14 s | 215 s | 86 s | 4.4 GB | 2.3 GB |

Before, every text was padded to 256 tokens and the model worked on the
padding too. Now texts are embedded shortest first and a batch is as long as
its longest text. The model file is quantized, so padding was never fully
masked out and a text's vector moves a little: the model id changed to
`all-MiniLM-L6-v2-ctx1-fit` and an index re-embeds once.

What moved, old vectors against new (`bench/lib/embed_oracle.py compare`):

| Repo | Cosine of a symbol's two vectors, mean | lowest | Ten nearest neighbours that stay |
|---|---|---|---|
| cake_wallet | 0.9924 | 0.9800 | 8.8 |
| mastodon | 0.9930 | 0.9843 | 8.9 |
| icecubesapp | 0.9934 | 0.9865 | 9.1 |

Whether a search still finds its target (`embed_oracle.py ranks`, exact
cosine over all vectors of cake_wallet, the query embedded as a search does):

| Queries | | Ranked first | In the first ten | Mean reciprocal rank |
|---|---|---|---|---|
| 36 written by hand (`speed/retrieval_queries.json`) | before | 7 | 27 | 0.357 |
| | after | 7 | 25 | 0.354 |
| 1,000 made from method names (`embed_oracle.py queries`) | before | 159 | 478 | 0.269 |
| | after | 163 | 474 | 0.272 |

Of the 36, 11 targets rank higher, 10 the same, 15 lower; of the 1,000, 377
higher, 287 the same, 336 lower, and 710 are in the first fifty both times.
The two that left the first ten of the 36 went from 10 to 11 and from 8 to
11. Results move around; they do not get worse on the whole.

Through the MCP server, fifteen searches on the three repos: fourteen keep
their first result, and the first ten share 4 to 10 results (median 9). The
same searches twice on one index give the same results, so the difference is
the change and not noise.

An index embedded before the change and scanned after re-embeds every symbol:
its vectors are then those of a fresh index (cosine 1.0000 at the lowest).

## The test suite

The tests were the slow part of every push: 506 s for `make cover`'s test
run on the day of this work (298 s on a quieter day). Measured again on
2026-12-29, same 8-core Mac, one core taken by another program:

| Way of running the whole suite | Before | After |
|---|---|---|
| Plain | 72 s | 46 s |
| Cross-package coverage only | 84 s | 55 s |
| Race detector only | 291 s | 212 s |
| Both, as `make cover` runs it | 298 s, 506 s that day | 254 s and 231 s |

6,010 test passes, 6,002 before. Total coverage 97.38% to 97.46%.

What changed, tests only:

- Three tests scanned the whole repo to ask about one function's callers.
  They now scan 41 files of it. Under the race detector they took 176, 153
  and 67 s; their packages now take 95, 87 and 53 s in all.
- Two fixtures wrote a row per statement. `internal/profile` went from 81
  to 12 s under the race detector.
- 392 of the 445 `internal/scan` tests run in parallel. The 53 others
  change something the whole process shares, or try the update lock once.

The target was 150 s and it is missed. `internal/scan` takes 205 s as
`make cover` runs it and nothing else is close (the next is 95 s).
`TestRandomChangesMatchARebuild` holds about 100 s of that and cannot run
beside the others: it swaps the embedder for the whole process.

Checked and left alone:

- Reading file names without their contents in the random-changes test:
  same edits, same clock (103 s before, 118 and 100 s after). Reverted.
- Turning the race detector off for every package but `internal/scan`
  would save about 408 package-seconds and no wall time, since `scan` is
  the wait. It costs a second build and a merge of two profiles.
- A test that tries a file lock once cannot run beside tests that start
  processes: a child holds a copy of every open file until it runs its
  program. One such test failed 1 run in 7 until it was made sequential.
- The coverage profile is not the same twice. A few error returns are
  reached only when a cancelled update stops at that line
  (`scan/tests.go` 128, three in `internal/sqlite`), so two runs of one
  tree differ by 2 to 5 statements. One of them, in `scan/scan.go`, went
  missing in every race run once the tests ran in parallel; it now has
  its own test.

Stress: 20 shuffled runs of `scan`, `blast` and `mcpserver` under the race
detector, then, after the lock test was made sequential, 20 of `scan`
without it. No failure in either.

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

- A scan with nothing changed takes 2.6 s on twenty. What is left is a
  second walk of the tree for `.gitignore` files (0.45 s) and reading every
  file to hash it.
- Embedding still peaks above 4 GB on a repo of 16,000 symbols.
- Writing links is one insert each, 4 to 9 s on the larger repos.
- The `internal/scan` tests take 205 s the way `make cover` runs them, 465 s
  on the same day before the test work. One test holds 100 s of it.

## Run it again

```
python3 improvement-loop/bench/lib/scan_oracle.py time bin/sense <repo> 3
python3 improvement-loop/bench/lib/scan_oracle.py dump <repo>/.sense/index.db out.txt
python3 improvement-loop/bench/lib/embed_oracle.py ranks <repo>/.sense/index.db improvement-loop/speed/retrieval_queries.json
python3 improvement-loop/bench/lib/embed_oracle.py compare before.db after.db
```

Scan a copy of the repo, never a bench baseline.
