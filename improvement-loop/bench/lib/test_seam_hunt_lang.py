#!/usr/bin/env python3
"""seam_hunt reads a clone's language from its files. A wrong read prints
PRECISION=0.00, the best value there is, so each case here once misread."""
import os
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import seam_hunt  # noqa: E402


class DetectLang(unittest.TestCase):
    def lang(self, *files):
        with tempfile.TemporaryDirectory() as d:
            for f in files:
                path = os.path.join(d, f)
                os.makedirs(os.path.dirname(path), exist_ok=True)
                open(path, "w").close()
            subprocess.run(["git", "init", "-q"], cwd=d, check=True)
            subprocess.run(["git", "add", "-A"], cwd=d, check=True)
            return seam_hunt.detect_lang(d)

    def test_ios_app_with_a_fastlane_gemfile_is_swift(self):
        self.assertEqual("swift", self.lang(
            "Gemfile", "App.xcodeproj/project.pbxproj", "A.swift", "B.swift",
            "fastlane/x.rb"))

    def test_rails_app_with_an_ios_folder_stays_ruby(self):
        self.assertEqual("ruby", self.lang(
            "Gemfile", "app/a.rb", "app/b.rb", "ios/App.xcodeproj/project.pbxproj",
            "ios/A.swift"))

    def test_typescript_app_with_an_ios_folder_stays_typescript(self):
        self.assertEqual("typescript", self.lang(
            "package.json", "src/a.ts", "src/b.ts",
            "ios/App.xcodeproj/project.pbxproj", "ios/A.swift"))

    def test_swift_test_targets_are_tests(self):
        is_test = seam_hunt.LANGS["swift"]["is_test"]
        self.assertTrue(is_test("iOS/DuckDuckGoTests/Helper.swift"))
        self.assertTrue(is_test("Sources/App/ThingTests.swift"))
        self.assertFalse(is_test("iOS/DuckDuckGo/Settings/SettingsViewModel.swift"))


if __name__ == "__main__":
    unittest.main()
