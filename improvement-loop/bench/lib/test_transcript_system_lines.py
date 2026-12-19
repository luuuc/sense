"""Transcript readers must survive the CLI's `"event": "ui.render"` system lines.

The Claude CLI writes `{"type":"system","subtype":"ui_invalidate","event":"ui.render",...}`
into transcripts. Readers that took `obj.get("event", obj)` as an object crashed on the
string. The line carries nothing a reader counts, so it must be skipped, and the
assistant/tool events around it must still be read.
"""
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import scorer  # noqa: E402

UI_RENDER = {"type": "system", "subtype": "ui_invalidate", "event": "ui.render",
             "prompts_screened": True, "session_id": "s-1"}
ASSISTANT = {"type": "assistant", "message": {
    "content": [{"type": "tool_use", "id": "t1", "name": "Grep", "input": {"pattern": "X"}},
                {"type": "text", "text": "found X"}],
    "usage": {"input_tokens": 10, "output_tokens": 5}}}


class TranscriptSystemLines(unittest.TestCase):
    def setUp(self):
        fd, self.path = tempfile.mkstemp(suffix=".json")
        with os.fdopen(fd, "w") as fh:
            for obj in (UI_RENDER, ASSISTANT, UI_RENDER):
                fh.write(json.dumps(obj) + "\n")

    def tearDown(self):
        os.remove(self.path)

    def test_parse_skips_ui_render_and_reads_the_assistant_event(self):
        t = scorer.parse_transcript(self.path)
        self.assertEqual([c["name"] for c in t["tool_calls"]], ["Grep"])
        self.assertEqual(t["session_id"], "s-1")


if __name__ == "__main__":
    unittest.main()
