#!/usr/bin/env python3
"""Behaviour pins for the call-link accuracy check.

Two things must hold or the table means nothing: the same tree and seed give the
same sample even when the index was rebuilt with other row ids, and a verdict is
only counted when it quotes the line it judges.
"""
import os
import sqlite3
import sys

import pytest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import link_sample

SCHEMA = """
CREATE TABLE sense_files (id INTEGER PRIMARY KEY, path TEXT, language TEXT);
CREATE TABLE sense_symbols (id INTEGER PRIMARY KEY, file_id INTEGER, qualified TEXT,
                            kind TEXT, line_start INTEGER);
CREATE TABLE sense_edges (id INTEGER PRIMARY KEY, source_id INTEGER, target_id INTEGER,
                          kind TEXT, file_id INTEGER, line INTEGER, confidence REAL);
"""


def build(root, order=1):
    """A repo of one Go file with 60 calls at 1.0 and 3 at 0.3, plus one Ruby call.
    `order` reverses the insert order, as a rebuilt index may."""
    os.makedirs(os.path.join(root, ".sense"))
    with open(os.path.join(root, "a.go"), "w") as f:
        f.write("".join("\tcall%d()\n" % i for i in range(1, 64)))
    db = sqlite3.connect(os.path.join(root, ".sense", "index.db"))
    db.executescript(SCHEMA)
    db.execute("INSERT INTO sense_files VALUES (1, 'a.go', 'go'), (2, 'b.rb', 'ruby')")
    db.execute("INSERT INTO sense_symbols VALUES (1, 1, 'pkg.Caller', 'function', 1)")
    db.execute("INSERT INTO sense_symbols VALUES (2, 2, 'Other', 'class', 1)")
    lines = list(range(1, 64))[::order]
    for n, line in enumerate(lines):
        sym = 10 + n
        db.execute("INSERT INTO sense_symbols VALUES (?, 1, ?, 'function', ?)",
                   (sym, "pkg.call%d" % line, 100 + line))
        db.execute("INSERT INTO sense_edges (source_id, target_id, kind, file_id, line, confidence)"
                   " VALUES (1, ?, 'calls', 1, ?, ?)", (sym, line, 1.0 if line <= 60 else 0.3))
    db.execute("INSERT INTO sense_edges (source_id, target_id, kind, file_id, line, confidence)"
               " VALUES (2, 2, 'calls', 2, 1, 1.0)")
    db.execute("INSERT INTO sense_edges (source_id, target_id, kind, file_id, line, confidence)"
               " VALUES (1, 10, 'inherits', 1, 1, 1.0)")
    db.commit()
    db.close()
    return root


def judged(rows, verdict="right"):
    return [dict(r, verdict=verdict, quote=r["text"], why="read it") for r in rows]


def test_a_band_is_capped_and_a_small_band_is_taken_whole(tmp_path):
    rows = link_sample.sample(build(str(tmp_path)), "go", "35", 40)

    assert [r["band"] for r in rows].count("1.0") == 40
    assert [r["band"] for r in rows].count("0.3") == 3
    assert {r["band_total"] for r in rows if r["band"] == "1.0"} == {60}
    assert all(r["path"] == "a.go" for r in rows)
    assert rows[0]["text"] == "call%d()" % rows[0]["line"]


def test_a_rebuilt_index_gives_the_same_sample(tmp_path):
    first = link_sample.sample(build(str(tmp_path / "a")), "go", "35", 40)
    again = link_sample.sample(build(str(tmp_path / "b"), order=-1), "go", "35", 40)

    assert [r["key"] for r in first] == [r["key"] for r in again]
    other_seed = link_sample.sample(str(tmp_path / "a"), "go", "36", 40)
    assert [r["key"] for r in first] != [r["key"] for r in other_seed]


def test_verdicts_are_counted_per_band(tmp_path):
    repo = build(str(tmp_path))
    rows = judged(link_sample.sample(repo, "go", "35", 40))
    rows[0]["verdict"] = "wrong"
    rows[-1]["verdict"] = "unclear"

    bands = link_sample.tally(repo, "go", rows, "35", 40)

    assert bands["1.0"] == {"total": 60, "sampled": 40, "right": 39, "wrong": 1, "unclear": 0}
    assert bands["0.3"] == {"total": 3, "sampled": 3, "right": 2, "wrong": 0, "unclear": 1}
    table = link_sample.render(repo, "go", bands, "35")
    assert "| 1.0 | 60 | 40 | 39 | 1 | 0 |" in table
    assert table.index("| 1.0 |") < table.index("| 0.3 |")


@pytest.mark.parametrize("spoil, message", [
    (lambda rows: rows[0].update(quote="something else()"), "quote is not the text"),
    (lambda rows: rows[0].update(quote=""), "quote is not the text"),
    (lambda rows: rows[0].update(verdict="fine"), "verdict must be one of"),
    (lambda rows: rows[0].update(why=""), "no reason given"),
    (lambda rows: rows.pop(), "no verdict"),
    (lambda rows: rows.append(dict(rows[0])), "judged twice"),
    (lambda rows: rows.append(dict(rows[0], key="made up")), "not in the sample"),
    (lambda rows: rows.append({"verdict": "right"}), "a verdict has no key"),
])
def test_a_verdict_that_cannot_be_checked_is_refused(tmp_path, spoil, message):
    repo = build(str(tmp_path))
    rows = judged(link_sample.sample(repo, "go", "35", 40))
    spoil(rows)

    with pytest.raises(ValueError, match=message):
        link_sample.tally(repo, "go", rows, "35", 40)


def test_a_line_that_is_gone_reads_as_empty(tmp_path):
    repo = build(str(tmp_path))

    assert link_sample.line_text(repo, "a.go", 999) == ""
    assert link_sample.line_text(repo, "missing.go", 1) == ""


def test_the_command_writes_a_sample_and_then_its_table(tmp_path, capsys):
    import json
    repo = build(str(tmp_path))

    assert link_sample.main(["sample", "--repo", repo, "--lang", "go"]) == 0
    rows = [json.loads(x) for x in capsys.readouterr().out.splitlines()]
    path = str(tmp_path / "verdicts.jsonl")
    with open(path, "w") as f:
        f.write("\n".join(json.dumps(r) for r in judged(rows)))

    assert link_sample.main(["table", "--repo", repo, "--lang", "go", path]) == 0
    assert "| 0.3 | 3 | 3 | 3 | 0 | 0 |" in capsys.readouterr().out

    with open(path, "w") as f:
        f.write(json.dumps(judged(rows)[0]))
    assert link_sample.main(["table", "--repo", repo, "--lang", "go", path]) == 1
    assert "no verdict" in capsys.readouterr().err


def test_readers_get_the_whole_sample_without_its_band(tmp_path):
    repo = build(str(tmp_path))
    rows = link_sample.sample(repo, "go", "35", 40)

    split = link_sample.parts(repo, "go", "35", 40, 3)

    assert sorted(r["key"] for part in split for r in part) == sorted(r["key"] for r in rows)
    assert [len(part) for part in split] == [15, 14, 14]
    assert all("band" not in r and "band_total" not in r for part in split for r in part)
    assert split == link_sample.parts(repo, "go", "35", 40, 3)


def test_the_hand_read_rows_are_drawn_by_the_seed(tmp_path):
    repo = build(str(tmp_path))
    verdicts = judged(link_sample.sample(repo, "go", "35", 40))
    for row in verdicts:
        del row["band"]

    first = link_sample.spot(repo, "go", verdicts, "35", 40)

    assert len(first) == 10
    assert all(r["band"] in ("1.0", "0.3") for r in first)
    assert first == link_sample.spot(repo, "go", list(reversed(verdicts)), "35", 40)
    assert first != link_sample.spot(repo, "go", verdicts, "36", 40)
    assert len(link_sample.spot(repo, "go", verdicts[:4], "35", 40)) == 4


def test_a_link_with_no_line_is_judged_on_any_line_of_its_file(tmp_path):
    repo = build(str(tmp_path))
    db = sqlite3.connect(os.path.join(repo, ".sense", "index.db"))
    db.execute("UPDATE sense_edges SET line = NULL WHERE confidence = 0.3")
    db.commit()
    db.close()
    rows = judged(link_sample.sample(repo, "go", "35", 40))
    lost = [r for r in rows if r["band"] == "0.3"]
    assert [r["text"] for r in lost] == ["", "", ""]

    with pytest.raises(ValueError, match="the quote must be a line of a.go"):
        link_sample.tally(repo, "go", rows, "35", 40)

    lost[0].update(verdict="right", quote="  call7()")
    lost[1].update(verdict="wrong", quote="call8()")
    lost[2].update(verdict="unclear", quote="")
    assert link_sample.tally(repo, "go", rows, "35", 40)["0.3"] == {
        "total": 3, "sampled": 3, "right": 1, "wrong": 1, "unclear": 1}


def test_the_command_splits_reads_several_files_and_draws_the_spot_rows(tmp_path, capsys):
    import json
    repo = build(str(tmp_path / "repo"))
    out = str(tmp_path / "out")

    assert link_sample.main(["parts", "--repo", repo, "--lang", "go", "--out", out]) == 0
    files = [line.split()[0] for line in capsys.readouterr().out.splitlines()]
    assert [os.path.basename(f) for f in files] == ["go.part1.jsonl", "go.part2.jsonl", "go.part3.jsonl"]
    for path in files:
        rows = [json.loads(x) for x in open(path)]
        with open(path, "w") as f:
            f.write("\n".join(json.dumps(r) for r in judged(rows)))

    assert link_sample.main(["table", "--repo", repo, "--lang", "go"] + files) == 0
    assert "| 1.0 | 60 | 40 | 40 | 0 | 0 |" in capsys.readouterr().out
    assert link_sample.main(["spot", "--repo", repo, "--lang", "go"] + files) == 0
    assert len(capsys.readouterr().out.splitlines()) == 10

    for argv in (["parts", "--repo", repo, "--lang", "go"], ["table", "--repo", repo, "--lang", "go"]):
        with pytest.raises(SystemExit):
            link_sample.main(argv)


def test_a_call_written_outside_any_symbol_is_sampled_too(tmp_path):
    repo = build(str(tmp_path))
    db = sqlite3.connect(os.path.join(repo, ".sense", "index.db"))
    db.execute("INSERT INTO sense_edges (source_id, target_id, kind, file_id, line, confidence)"
               " VALUES (NULL, 10, 'calls', 1, 5, 0.9)")
    db.commit()
    db.close()

    rows = [r for r in link_sample.sample(repo, "go", "35", 40) if r["band"] == "0.9"]

    assert [(r["source"], r["line"]) for r in rows] == [("(file level)", 5)]


def test_a_link_stored_twice_needs_two_verdicts(tmp_path):
    repo = build(str(tmp_path))
    db = sqlite3.connect(os.path.join(repo, ".sense", "index.db"))
    for _ in range(2):
        db.execute("INSERT INTO sense_edges (source_id, target_id, kind, file_id, line, confidence)"
                   " VALUES (NULL, 10, 'calls', 1, 5, 0.9)")
    db.commit()
    db.close()
    rows = judged(link_sample.sample(repo, "go", "35", 40))
    twice = [r for r in rows if r["band"] == "0.9"]
    assert len(twice) == 2 and twice[0]["key"] == twice[1]["key"]

    assert link_sample.tally(repo, "go", rows, "35", 40)["0.9"]["right"] == 2
    with pytest.raises(ValueError, match="no verdict"):
        link_sample.tally(repo, "go", rows[1:] if rows[0]["band"] == "0.9" else
                          [r for r in rows if r is not twice[0]], "35", 40)
