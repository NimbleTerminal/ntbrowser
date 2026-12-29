# Copyright (c) 2026 Neomantra Corp. All rights reserved.
# SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
import hashlib
import io
from pathlib import Path
import re
import struct
import tarfile
import tempfile
import unittest

from release import checked_tag, homebrew_cask, release_notes, verify_archives


def mach_o(oldest=(13, 0), libraries=("/usr/lib/libSystem.B.dylib",)):
    """A macOS program's header: what it runs on, and what it is linked with."""
    commands = [struct.pack("<6I", 0x32, 24, 1, oldest[0] << 16 | oldest[1] << 8, 0, 0)]
    for library in libraries:
        name = library.encode() + b"\0" * (8 - len(library) % 8)
        commands.append(struct.pack("<6I", 0xC, 24 + len(name), 24, 0, 0, 0) + name)
    return struct.pack("<8I", 0xFEEDFACF, 0, 0, 2, len(commands), sum(map(len, commands)), 0, 0) + b"".join(commands)


PLAYS = mach_o(libraries=("/System/Library/Frameworks/CoreAudio.framework/Versions/A/CoreAudio",))


def workflow(name):
    """A workflow's text without its comment lines."""
    path = Path(__file__).parent.parent / ".github" / "workflows" / name
    return re.sub(r"(?m)^ *#.*\n", "", path.read_text())


class WorkflowTests(unittest.TestCase):
    def test_release_is_built_on_githubs_mac_from_source(self):
        release = workflow("release.yml")
        self.assertNotIn("MACOS_RUNNER", release)
        job = release[release.index("\n  release:\n"):]
        self.assertIn("\n    runs-on: macos-latest\n", job)
        self.assertEqual(job.count("uses: actions/setup-go@"), 1)
        self.assertIn("\n          cache: false\n", job)

    def test_checks_that_may_run_elsewhere_hold_nothing_secret(self):
        check = workflow("check.yml")
        self.assertIn("vars.MACOS_RUNNER", check)
        self.assertNotIn("secrets", check)
        self.assertNotIn(": write", check)
        self.assertNotIn("secrets: inherit", workflow("release.yml"))

    def test_releases_are_tested_on_macos(self):
        job = workflow("check.yml").split("\n  macos:\n")[1]
        self.assertIn("\n    if: inputs.ref || ", job)
        self.assertIn("\n    needs: [linux, media]\n", job)
        self.assertRegex(workflow("release.yml"), r"check\.yml\n    with:\n      ref: ")


class ReleaseTests(unittest.TestCase):
    def test_tags_are_version_names(self):
        for tag in ("v0.1.0", "v1.2.3-rc.1"):
            self.assertEqual(checked_tag(tag), tag)
        for tag in ("main", "v01.2.3", "v1.2.3\n", "v1.2.3;echo bad", "--help", "../../main"):
            with self.assertRaises(ValueError, msg=tag):
                checked_tag(tag)

    def test_notes_use_only_the_tagged_release(self):
        changelog = "# CHANGELOG\n\n## Unreleased\n\n- Future\n\n## v0.1.0 (2026-11-05)\n\n- First release\n\n## v0.0.1 (2026-10-01)\n\n- Old\n"
        self.assertEqual(release_notes(changelog, "v0.1.0"), "- First release\n")
        for bad in ("## v0.1.0 (unreleased)\n- Draft", "## v0.1.0 (2026-11-05)\n\n## Other\n- Not this release", "## Unreleased\n- Future"):
            with self.assertRaises(ValueError):
                release_notes(bad, "v0.1.0")

    def packages(self, dist, missing=None, executable=True, version="0.1.0", sound=PLAYS, everywhere=False, plain=None):
        paths = []
        files = ["ntbrowser", "glynx", "ntbrowser-media", "README.md", "CHANGELOG.md", "LICENSE", "LICENSE-COMMERCIAL.md", "THIRD_PARTY_NOTICES.md", "licenses/ntbrowser-media-THIRD_PARTY_NOTICES.md"]
        mac_only = ["ntbrowser-sound", "licenses/ntbrowser-sound-THIRD_PARTY_NOTICES.md"]
        for os in ("linux", "darwin"):
            for arch in ("amd64", "arm64"):
                path = dist / f"ntbrowser_{version}_{os}_{arch}.tar.gz"
                paths.append(path)
                with tarfile.open(path, "w:gz") as archive:
                    for name in files + (mac_only if everywhere or os == "darwin" else []):
                        if name == missing:
                            continue
                        content = {"ntbrowser": mach_o(), "ntbrowser-sound": sound}.get(name, b"fixture")
                        member = tarfile.TarInfo(name)
                        member.size = len(content)
                        program = name in ("ntbrowser", "glynx", "ntbrowser-media", "ntbrowser-sound")
                        member.mode = 0o755 if executable and program and name != plain else 0o644
                        archive.addfile(member, io.BytesIO(content))
        (dist / "checksums.txt").write_text("".join(f"{hashlib.sha256(p.read_bytes()).hexdigest()}  {p.name}\n" for p in paths))
        return paths

    def test_complete_packages(self):
        with tempfile.TemporaryDirectory() as directory:
            dist = Path(directory)
            self.packages(dist)
            verify_archives(dist)

    def test_missing_helper_or_license_and_nonexecutable_binary(self):
        for missing, executable in (("glynx", True), ("ntbrowser-media", True), ("licenses/ntbrowser-media-THIRD_PARTY_NOTICES.md", True), (None, False)):
            with tempfile.TemporaryDirectory() as directory:
                dist = Path(directory)
                self.packages(dist, missing, executable)
                with self.assertRaises(ValueError):
                    verify_archives(dist)

    def test_sound_helper(self):
        mute = mach_o()
        newer = mach_o((27, 2), ("/System/Library/Frameworks/CoreAudio.framework/Versions/A/CoreAudio",))
        for wrong, message in (
            ({"missing": "ntbrowser-sound"}, "wrong package contents"),
            ({"missing": "licenses/ntbrowser-sound-THIRD_PARTY_NOTICES.md"}, "wrong package contents"),
            ({"everywhere": True}, "wrong package contents: .*_linux_"),
            ({"plain": "ntbrowser-sound"}, "non-executable ntbrowser-sound"),
            ({"sound": mute}, "cannot play"),
            ({"sound": newer}, "newer macOS"),
            ({"sound": newer, "version": "0.1.0-SNAPSHOT-abcdef0"}, "newer macOS"),
            ({"sound": b"fixture"}, "not a macOS program"),
        ):
            with self.subTest(wrong), tempfile.TemporaryDirectory() as directory:
                self.packages(Path(directory), **wrong)
                with self.assertRaisesRegex(ValueError, message):
                    verify_archives(Path(directory))
        # Snapshots are also made on Linux, which cannot build one that plays.
        with tempfile.TemporaryDirectory() as directory:
            self.packages(Path(directory), sound=mute, version="0.1.0-SNAPSHOT-abcdef0")
            verify_archives(Path(directory))

    def test_checksum_and_target_coverage(self):
        for missing in (False, True):
            with tempfile.TemporaryDirectory() as directory:
                dist = Path(directory)
                paths = self.packages(dist)
                if missing:
                    paths[0].unlink()
                else:
                    with paths[0].open("ab") as archive:
                        archive.write(b"corruption")
                with self.assertRaises(ValueError):
                    verify_archives(dist)

    def test_cask_uses_exact_release_hashes_and_all_binaries(self):
        with tempfile.TemporaryDirectory() as directory:
            dist = Path(directory)
            archives = self.packages(dist)
            cask = homebrew_cask(dist, "v0.1.0")
            for archive in archives:
                if "_darwin_" in archive.name:
                    self.assertIn(hashlib.sha256(archive.read_bytes()).hexdigest(), cask)
            self.assertIn('binary "ntbrowser"', cask)
            self.assertIn('binary "glynx"', cask)
            self.assertIn('binary "ntbrowser-media"', cask)
            self.assertIn('binary "ntbrowser-sound"', cask)
            self.assertIn('version "0.1.0"', cask)
            with self.assertRaises(FileNotFoundError):
                homebrew_cask(dist, "v0.2.0")
