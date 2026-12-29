#!/usr/bin/env python3
"""Proof for a change to how texts are embedded.

Such a change moves every vector, so the index cannot stay the same bytes.
What must hold is that a search still finds what it found.

  embed_oracle.py ranks <index.db> <queries.json>
  embed_oracle.py compare <before index.db> <after index.db>
  embed_oracle.py queries <index.db> <how many>

`ranks` prints where the known target of each query ranks among the stored
vectors of an index. The index must be embedded by the checked-out code
(`sense scan -embed`), since the query is embedded by that code too. Run it
before the change and after, on the same repo, and compare.

`queries` writes a larger set for `ranks`, made from the index itself: the
name of a method split into its words is the query, the method is the target.
Such a query is easier than one a person writes, but a thousand of them tell
a real shift from the noise of a few dozen.

`compare` puts the vectors of two indexes of the same repo side by side: the
cosine between the two vectors of each symbol, and how many of the ten
nearest neighbours of a symbol stay the same, over 500 symbols.
"""
import os
import sqlite3
import subprocess
import sys

REPO = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "..", ".."))


def ranks(index, queries):
    env = dict(os.environ, SENSE_RETRIEVAL_INDEX=os.path.abspath(index),
               SENSE_RETRIEVAL_QUERIES=os.path.abspath(queries))
    done = subprocess.run(["go", "test", "-count=1", "-v", "-run", "TestRetrievalRanks", "./internal/search/"],
                          cwd=REPO, env=env, capture_output=True, text=True)
    if done.returncode != 0:
        sys.exit(done.stdout + done.stderr)
    for line in done.stdout.splitlines():
        if "retrieval_rank_test.go" in line:
            print(line.split(": ", 1)[1])


def queries(index, count):
    import hashlib
    import json
    import re
    rows = sqlite3.connect(index).execute(
        """SELECT s.qualified, s.name FROM sense_symbols s JOIN sense_embeddings e ON e.symbol_id = s.id
           WHERE s.kind IN ('method', 'function')
           GROUP BY s.qualified HAVING count(*) = 1""").fetchall()
    made = []
    for qualified, name in rows:
        words = re.findall(r"[A-Z]?[a-z]+|[A-Z]+(?![a-z])", name)
        if len(words) >= 3:
            made.append({"query": " ".join(w.lower() for w in words), "target": qualified})
    # A fixed sample whatever the order of the rows.
    made.sort(key=lambda q: hashlib.sha256(q["target"].encode()).hexdigest())
    print(json.dumps(made[:count], indent=1))


def vectors(index):
    import numpy
    rows = sqlite3.connect(index).execute(
        """SELECT f.path || '#' || s.qualified || '#' || s.line_start, e.vector
           FROM sense_embeddings e JOIN sense_symbols s ON s.id = e.symbol_id
           JOIN sense_files f ON f.id = s.file_id""").fetchall()
    return {name: numpy.frombuffer(blob, dtype="<f4") for name, blob in rows}


def compare(before, after):
    import numpy
    a, b = vectors(before), vectors(after)
    names = sorted(a.keys() & b.keys())
    print(f"{len(a)} vectors before, {len(b)} after, {len(names)} of the same symbols")
    va, vb = numpy.stack([a[n] for n in names]), numpy.stack([b[n] for n in names])
    cosine = (va * vb).sum(axis=1)
    print(f"cosine between the two vectors of a symbol: mean {cosine.mean():.4f}, lowest {cosine.min():.4f}")
    sample = numpy.linspace(0, len(names) - 1, 500, dtype=int)
    same = 0
    for i in sample:
        top_a = set(numpy.argsort(-(va @ va[i]))[1:11])
        top_b = set(numpy.argsort(-(vb @ vb[i]))[1:11])
        same += len(top_a & top_b)
    print(f"ten nearest neighbours that stay, over {len(sample)} symbols: {same / len(sample):.1f} of 10")


if __name__ == "__main__":
    if len(sys.argv) == 4 and sys.argv[1] == "ranks":
        ranks(sys.argv[2], sys.argv[3])
    elif len(sys.argv) == 4 and sys.argv[1] == "queries":
        queries(sys.argv[2], int(sys.argv[3]))
    elif len(sys.argv) == 4 and sys.argv[1] == "compare":
        compare(sys.argv[2], sys.argv[3])
    else:
        sys.exit(__doc__)
