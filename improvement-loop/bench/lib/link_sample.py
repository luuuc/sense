#!/usr/bin/env python3
"""Accuracy check for call links: sample them, then count the verdicts.

    link_sample.py sample --repo DIR --lang go [--seed 35] [--per-band 40] > sample.jsonl
    link_sample.py parts  --repo DIR --lang go --out OUTDIR [--parts 3]
    link_sample.py table  --repo DIR --lang go verdicts.jsonl [more.jsonl ...]
    link_sample.py spot   --repo DIR --lang go verdicts.jsonl [more.jsonl ...]

`sample` reads DIR/.sense/index.db and draws up to --per-band call links from each
confidence band of one language. The draw depends only on the index content and the
seed, never on row ids, so a rebuilt index of the same tree gives the same sample.

A reader then copies each row to a verdict file and adds three fields:
    "verdict": "right" | "wrong" | "unclear"
    "quote":   the text of the call line, copied from the source file
    "why":     one sentence
A link is right only if the call at that line can reach that target.

A link with no line (an empty "text") was inferred, not read from one call: a Rails
controller linked to its model by name, say. It is right if the source's file uses the
target, and the quote is then any line of that file that shows it. Without such a line
the verdict is "wrong", or "unclear" with no quote.

`parts` writes the sample for the readers: shuffled, split in files, with the band
removed so that it cannot sway a verdict. `table` refuses a verdict whose quote is not
the text of the sampled line, then prints one markdown row per band. `spot` prints ten
verdicts drawn by the seed, for a person to read against the source.
"""
import argparse
import json
import os
import random
import sqlite3
import subprocess
import sys

VERDICTS = ("right", "wrong", "unclear")

QUERY = """
SELECT printf('%.1f', e.confidence), f.path, e.line, COALESCE(s.qualified, '(file level)'),
       t.qualified, t.kind, tf.path, t.line_start
FROM sense_edges e
JOIN sense_files f    ON f.id = e.file_id
LEFT JOIN sense_symbols s ON s.id = e.source_id
JOIN sense_symbols t  ON t.id = e.target_id
JOIN sense_files tf   ON tf.id = t.file_id
WHERE e.kind = 'calls' AND f.language = ?
ORDER BY f.path, e.line, 4, t.qualified, tf.path, t.line_start
"""


def links(repo, lang):
    """Every call link of one language, grouped by band, in a stable order."""
    db = sqlite3.connect("file:%s?mode=ro" % os.path.join(repo, ".sense", "index.db"), uri=True)
    bands = {}
    for band, path, line, source, target, kind, tpath, tline in db.execute(QUERY, (lang,)):
        bands.setdefault(band, []).append({
            "key": "%s:%s %s -> %s@%s:%s" % (path, line, source, target, tpath, tline),
            "band": band,
            "path": path, "line": line, "source": source,
            "target": target, "target_kind": kind,
            "target_path": tpath, "target_line": tline,
        })
    db.close()
    return bands


def read_lines(repo, path):
    try:
        with open(os.path.join(repo, path), encoding="utf-8", errors="replace") as f:
            return f.read().split("\n")
    except OSError:
        return []


def line_text(repo, path, line):
    """The source line a link sits on, stripped; empty when it cannot be read."""
    rows = read_lines(repo, path)
    if not line or line > len(rows):
        return ""
    return rows[line - 1].strip()


def file_lines(repo, path):
    """Every non-blank line of a file, with its spaces squashed."""
    return {squash(row) for row in read_lines(repo, path)} - {""}


def sample(repo, lang, seed, per_band):
    out = []
    bands = links(repo, lang)
    for band in sorted(bands, reverse=True):
        rows = bands[band]
        if len(rows) > per_band:
            rows = random.Random("%s|%s|%s" % (seed, lang, band)).sample(rows, per_band)
        for row in sorted(rows, key=lambda r: r["key"]):
            row["band_total"] = len(bands[band])
            row["text"] = line_text(repo, row["path"], row["line"])
            out.append(row)
    return out


def squash(text):
    return " ".join(text.split())


def check_verdict(repo, row):
    """Why a verdict cannot be counted, or None when it can."""
    if row.get("verdict") not in VERDICTS:
        return "verdict must be one of %s" % ", ".join(VERDICTS)
    if not row.get("why"):
        return "no reason given"
    text = line_text(repo, row["path"], row["line"])
    if not text:
        if row["verdict"] == "unclear" or squash(row.get("quote") or "") in file_lines(repo, row["path"]):
            return None
        return "the link has no line, so the quote must be a line of %s" % row["path"]
    if not row.get("quote") or squash(row["quote"]) != squash(text):
        return "quote is not the text of %s:%s" % (row["path"], row["line"])
    return None


def parts(repo, lang, seed, per_band, count):
    """The sample as `count` shuffled lists of rows without their band."""
    rows = sample(repo, lang, seed, per_band)
    random.Random("%s|%s|parts" % (seed, lang)).shuffle(rows)
    hidden = [{k: v for k, v in r.items() if k not in ("band", "band_total")} for r in rows]
    return [hidden[i::count] for i in range(count)]


SPOT_ROWS = 10


def spot(repo, lang, verdicts, seed, per_band):
    """Up to SPOT_ROWS judged rows, drawn by the seed, with their band put back."""
    count = SPOT_ROWS
    band = {r["key"]: r["band"] for r in sample(repo, lang, seed, per_band)}
    rows = sorted((r for r in verdicts if r.get("key") in band), key=lambda r: r["key"])
    if len(rows) > count:
        rows = random.Random("%s|%s|spot" % (seed, lang)).sample(rows, count)
    return [dict(r, band=band[r["key"]]) for r in rows]


def covered(repo, lang, verdicts, seed, per_band):
    """Sample rows paired with their verdicts. Raises ValueError unless they match exactly.

    The index can hold the same link twice (two rows for one file-level call), so a key
    may be sampled more than once and then needs as many verdicts."""
    waiting, errors, pairs = {}, [], []
    for row in sample(repo, lang, seed, per_band):
        waiting.setdefault(row["key"], []).append(row)
    known = set(waiting)
    for row in verdicts:
        if "key" not in row:
            errors.append("a verdict has no key")
        elif row["key"] not in known:
            errors.append("not in the sample: %s" % row["key"])
        elif not waiting[row["key"]]:
            errors.append("judged twice: %s" % row["key"])
        else:
            pairs.append((waiting[row["key"]].pop(), row))
            problem = check_verdict(repo, row)
            if problem:
                errors.append("%s: %s" % (row["key"], problem))
    errors += ["no verdict: %s" % k for k in sorted(known) for _ in waiting[k]]
    if errors:
        raise ValueError("\n".join(errors))
    return pairs


def tally(repo, lang, verdicts, seed, per_band):
    """Counts per band. Raises ValueError unless the verdicts cover the sample exactly."""
    bands = {}
    for row, verdict in covered(repo, lang, verdicts, seed, per_band):
        b = bands.setdefault(row["band"], {"total": row["band_total"], "sampled": 0,
                                           "right": 0, "wrong": 0, "unclear": 0})
        b["sampled"] += 1
        b[verdict["verdict"]] += 1
    return bands


def head(repo):
    r = subprocess.run(["git", "-C", repo, "rev-parse", "--short", "HEAD"],
                       capture_output=True, text=True)
    return r.stdout.strip() or "unknown"


def render(repo, lang, bands, seed):
    name = "%s@%s" % (os.path.basename(os.path.abspath(repo)), head(repo))
    lines = ["| Language | Repo | Seed | Band | Links | Sampled | Right | Wrong | Unclear |",
             "|---|---|---|---|---|---|---|---|---|"]
    for band in sorted(bands, reverse=True):
        b = bands[band]
        lines.append("| %s | %s | %s | %s | %d | %d | %d | %d | %d |" % (
            lang, name, seed, band, b["total"], b["sampled"], b["right"], b["wrong"], b["unclear"]))
    return "\n".join(lines)


def read_jsonl(path):
    with open(path, encoding="utf-8") as f:
        return [json.loads(x) for x in f if x.strip()]


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("mode", choices=("sample", "parts", "table", "spot"))
    ap.add_argument("verdicts", nargs="*")
    ap.add_argument("--repo", required=True)
    ap.add_argument("--lang", required=True)
    ap.add_argument("--seed", default="35")
    ap.add_argument("--per-band", type=int, default=40)
    ap.add_argument("--parts", type=int, default=3)
    ap.add_argument("--out")
    args = ap.parse_args(argv)

    if args.mode == "sample":
        for row in sample(args.repo, args.lang, args.seed, args.per_band):
            print(json.dumps(row, sort_keys=True))
        return 0
    if args.mode == "parts":
        if not args.out:
            ap.error("parts needs --out")
        os.makedirs(args.out, exist_ok=True)
        split = parts(args.repo, args.lang, args.seed, args.per_band, args.parts)
        for n, rows in enumerate(split, 1):
            path = os.path.join(args.out, "%s.part%d.jsonl" % (args.lang, n))
            with open(path, "w", encoding="utf-8") as f:
                f.write("".join(json.dumps(r, sort_keys=True) + "\n" for r in rows))
            print("%s %d" % (path, len(rows)))
        return 0
    if not args.verdicts:
        ap.error("%s needs a verdict file" % args.mode)
    verdicts = [row for path in args.verdicts for row in read_jsonl(path)]
    if args.mode == "spot":
        for row in spot(args.repo, args.lang, verdicts, args.seed, args.per_band):
            print(json.dumps(row, sort_keys=True, ensure_ascii=False))
        return 0
    try:
        bands = tally(args.repo, args.lang, verdicts, args.seed, args.per_band)
    except ValueError as e:
        print(e, file=sys.stderr)
        return 1
    print(render(args.repo, args.lang, bands, args.seed))
    return 0


if __name__ == "__main__":
    sys.exit(main())
