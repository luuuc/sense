#!/usr/bin/env python3
"""Proof and stopwatch for scan speed work.

A change that only makes the scan faster must leave the index the same.
`dump` writes every row of an index in a fixed order, with row ids
replaced by names, so two indexes can be compared with `cmp` or `diff`.
`time` scans a repo from nothing several times and prints the best run.

  scan_oracle.py dump <index.db> <out.txt>
  scan_oracle.py time <sense binary> <repo dir> [runs]
"""
import hashlib
import json
import os
import re
import shutil
import sqlite3
import subprocess
import sys
import zlib

# Symbols and edges are named by file path and qualified name: row ids
# depend on the order files finish parsing, which is not fixed.
SYMBOL = "(SELECT f.path || '#' || s.qualified FROM sense_symbols s JOIN sense_files f ON f.id = s.file_id WHERE s.id = {})"

SECTIONS = {
    "files": "SELECT path, language, hash, symbols FROM sense_files",
    "symbols": f"""
        SELECT f.path, s.qualified, s.name, s.kind, s.visibility, s.receiver,
               {SYMBOL.format('s.parent_id')}, s.line_start, s.line_end,
               s.docstring, s.complexity, s.snippet, s.name_parts
        FROM sense_symbols s JOIN sense_files f ON f.id = s.file_id""",
    "edges": f"""
        SELECT {SYMBOL.format('e.source_id')}, {SYMBOL.format('e.target_id')},
               e.kind, f.path, e.line, e.confidence
        FROM sense_edges e JOIN sense_files f ON f.id = e.file_id""",
    "call_types": f"""
        SELECT {SYMBOL.format('e.source_id')}, {SYMBOL.format('e.target_id')},
               e.kind, f.path, {SYMBOL.format('c.type_id')}
        FROM sense_call_types c JOIN sense_edges e ON e.id = c.edge_id
        JOIN sense_files f ON f.id = e.file_id""",
    "file_refs": """
        SELECT f.path, r.hash, r.data
        FROM sense_file_refs r JOIN sense_files f ON f.id = r.file_id""",
    "meta": "SELECT key, value FROM sense_meta WHERE key NOT IN ('last_scan_at', 'embedding_watermark')",
}


def stored_refs(data):
    """The references kept for a file, as text, with its edges sorted.

    Some extractors emit the edges of a file in an order that changes from
    one scan to the next, so the stored bytes cannot be compared as they are.
    """
    if not data:
        return ""
    refs = json.loads(zlib.decompress(data, -15))
    refs["Edges"] = sorted(json.dumps(e, sort_keys=True) for e in refs["Edges"])
    return json.dumps(refs, sort_keys=True)


def rows(db, name, query):
    """Every row of the query as one line of text, sorted."""
    out = []
    for row in db.execute(query):
        if name == "file_refs":
            row = row[:2] + (stored_refs(row[2]),)
        out.append("\t".join(repr(v) for v in row))
    return sorted(out)


def dump(index, out):
    db = sqlite3.connect(f"file:{index}?mode=ro", uri=True)
    db.text_factory = bytes  # a snippet can cut a character in two
    with open(out, "w") as f:
        for name, query in SECTIONS.items():
            lines = rows(db, name, query)
            digest = hashlib.sha256("\n".join(lines).encode()).hexdigest()[:16]
            print(f"{name:11} {len(lines):9} rows  {digest}")
            f.write(f"== {name}\n")
            f.writelines(line + "\n" for line in lines)


def measure(cmd):
    """Wall seconds and peak memory in GB of one command, from /usr/bin/time."""
    done = subprocess.run(["/usr/bin/time", "-l"] + cmd, capture_output=True, text=True)
    if done.returncode != 0:
        sys.exit(done.stderr)
    real = float(re.search(r"([\d.]+) real", done.stderr).group(1))
    peak = int(re.search(r"(\d+)\s+maximum resident", done.stderr).group(1))
    return real, peak / 1e9


def time_scans(binary, repo, runs):
    index = os.path.join(repo, ".sense")
    first, again = [], []
    for _ in range(runs):
        shutil.rmtree(index, ignore_errors=True)
        first.append(measure([binary, "scan", "-dir", repo, "-quiet"]))
        again.append(measure([binary, "scan", "-dir", repo, "-quiet"]))
    seconds, memory = min(first)
    print(f"{os.path.basename(os.path.abspath(repo))}: first scan {seconds:.1f} s, "
          f"peak memory {memory:.1f} GB, nothing changed {min(again)[0]:.1f} s")


def main(argv):
    if len(argv) == 4 and argv[1] == "dump":
        dump(argv[2], argv[3])
    elif len(argv) in (4, 5) and argv[1] == "time":
        time_scans(argv[2], argv[3], int(argv[4]) if len(argv) == 5 else 3)
    else:
        sys.exit(__doc__)


if __name__ == "__main__":
    main(sys.argv)
