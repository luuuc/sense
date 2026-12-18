"""mcp_probe must hold stdin open until every call has answered.

`sense mcp` cancels in-flight calls when its input closes. The fake server here
does the same: it answers a call only after a short delay, and drops every
answer once stdin has hit EOF. A probe that closes stdin right after writing
its requests gets nothing back from it.
"""
import os
import stat
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from mcp_probe import probe  # noqa: E402

FAKE_SERVER = r'''#!/usr/bin/env python3
import json, sys, threading, time
eof = threading.Event()
pending = []
def reader():
    for line in sys.stdin:
        pending.append(json.loads(line))
    eof.set()
threading.Thread(target=reader, daemon=True).start()
done = set()
while True:
    time.sleep(0.2)
    if eof.is_set():
        sys.exit(0)  # input closed: cancel whatever is still in flight
    for m in list(pending):
        mid = m.get("id")
        if mid is None or mid in done:
            continue
        done.add(mid)
        body = {"content": [{"type": "text", "text": "answer %d" % mid}]}
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": body}), flush=True)
'''


class ProbeHoldsStdinOpen(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.bin = os.path.join(self.tmp.name, "fake-sense")
        with open(self.bin, "w") as fh:
            fh.write(FAKE_SERVER)
        os.chmod(self.bin, os.stat(self.bin).st_mode | stat.S_IEXEC)

    def tearDown(self):
        self.tmp.cleanup()

    def test_every_call_answers_from_a_server_that_cancels_on_eof(self):
        calls = [{"name": "sense_status", "arguments": {}},
                 {"name": "sense_blast", "arguments": {"symbol": "X"}}]
        results, proc = probe(self.tmp.name, calls, self.bin, timeout=20)
        self.assertEqual(sorted(i for i, _ in results), [1, 2])
        self.assertEqual(dict(results)[2], "answer 2")
        self.assertEqual(proc.returncode, 0)


if __name__ == "__main__":
    unittest.main()
