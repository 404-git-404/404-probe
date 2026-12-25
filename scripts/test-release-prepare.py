#!/usr/bin/env python3
"""Check preparation with the version-independent README and release notes."""

import io
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile
import unittest

import release_prepare

ROOT = Path(__file__).resolve().parents[1]
START = "v1.5.1"
TARGET = "v1.6.0"
FLOOR = "v1.5.0"
NOTES = f"RELEASE_NOTES_{TARGET}.md"
WINDOW = "支持从 v1.5.1 或 v1.5.0 升级"


def tag_exists(tag):
    return subprocess.run(["git", "rev-parse", "--verify", "--quiet", f"refs/tags/{tag}^{{commit}}"],
                          cwd=ROOT, stdout=subprocess.DEVNULL).returncode == 0


@unittest.skipUnless(tag_exists(START), f"tag {START} is required")
class PrepareNotes(unittest.TestCase):
    def setUp(self):
        archive = subprocess.run(["git", "archive", START], cwd=ROOT, check=True,
                                 stdout=subprocess.PIPE).stdout
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
            tar.extractall(self.root, filter="data")
        registry = Path("scripts/r31-versions.json")
        (self.root / registry).write_bytes((ROOT / registry).read_bytes())

    def test_provided_notes_are_preserved_without_retargeting_readme(self):
        readme = self.root / "README.md"
        content = (ROOT / readme.name).read_bytes()
        readme.write_bytes(content)
        notes = f"# 404-probe {TARGET}\n\n{WINDOW}。手动替换二进制不保证。\n"

        release_prepare.prepare(self.root, TARGET, START, notes, upgrade_floor=FLOOR)

        self.assertEqual(readme.read_bytes(), content)
        self.assertEqual((self.root / NOTES).read_bytes(), notes.encode("utf-8"))

    def test_generated_notes_do_not_require_a_readme(self):
        readme = self.root / "README.md"
        readme.unlink()

        release_prepare.prepare(self.root, TARGET, START, None, upgrade_floor=FLOOR)

        self.assertFalse(readme.exists())
        notes = (self.root / NOTES).read_text(encoding="utf-8")
        self.assertTrue(notes.startswith(f"# 404-probe {TARGET}\n"))
        self.assertIn(WINDOW, notes)
        self.assertIn("数据库 schema 保持 50", notes)
        self.assertIn("手动替换二进制不保证", notes)

    def test_only_the_previous_and_target_notes_remain(self):
        older = ("RELEASE_NOTES_v0.6.md", "RELEASE_NOTES_v1.4.10.md", "RELEASE_NOTES_v1.5.0.md")
        previous = f"RELEASE_NOTES_{START}.md"
        kept = (previous, "RELEASE_NOTES_draft.md", "docs/RELEASE_NOTES_v1.0.0.md")
        (self.root / "docs").mkdir(exist_ok=True)
        for name in (*older, *kept):
            (self.root / name).write_bytes(f"{name}\n".encode())

        def files():
            return {path.relative_to(self.root).as_posix() for path in self.root.rglob("*") if path.is_file()}

        before = files()
        expected_gone = {name for name in before if re.fullmatch(r"RELEASE_NOTES_v[0-9.]+\.md", name)} - {previous}

        release_prepare.prepare(self.root, TARGET, START, None, upgrade_floor=FLOOR)

        self.assertTrue(set(older) <= expected_gone)
        self.assertEqual(before - files(), expected_gone)
        self.assertEqual(files() - before, {NOTES})
        for name in kept:
            self.assertEqual((self.root / name).read_bytes(), f"{name}\n".encode())

    def test_notes_for_wrong_upgrade_window_fail_before_writing(self):
        installer = self.root / "install.sh"
        before = installer.read_bytes()
        notes = f"# 404-probe {TARGET}\n\n支持从 {START} 升级。手动替换二进制不保证。\n"

        with self.assertRaisesRegex(ValueError, "selected upgrade window"):
            release_prepare.prepare(self.root, TARGET, START, notes, upgrade_floor=FLOOR)

        self.assertEqual(installer.read_bytes(), before)
        self.assertFalse((self.root / NOTES).exists())


if __name__ == "__main__":
    unittest.main()
