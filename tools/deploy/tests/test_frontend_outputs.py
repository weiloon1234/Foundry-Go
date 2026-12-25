"""What a release takes from the build of the frontends, whose packages run code. No Docker, npm or compiler."""
import io
import json
import os
from pathlib import Path
import runpy
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch

from test_local import metadata
from contracts import DeployError

VERSION = "20261225T000000Z-aaaaaaaaaaaa"
REQUEST = {"manifest": {"version": VERSION}}
MAPS = "storage/private-source-maps/" + VERSION


class FrontendOutputTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.source, self.built, self.work = (self.root / name for name in ("source", "built", "work"))
        self.archive = self.root / "frontends.tar"
        for tree in (self.source, self.built, self.work):
            for name, content in {"go.mod": "module example.com/app\n", "cmd/artisan/main.go": "package main\n",
                                  "web/package.json": "{}", "public/index.html": "old", "public/build/admin/old.js": "old",
                                  "public/embed.go": "package public\n"}.items():
                self.write(tree, name, content)
            (tree / "latest").symlink_to("cmd")

    def write(self, tree, name, content):
        path = tree / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content)

    def files(self, tree):
        return {path.relative_to(tree).as_posix(): path.read_text() for path in tree.rglob("*") if path.is_file()}

    def take(self):
        metadata.take_frontends(REQUEST, self.archive, self.source, self.work)

    def hand_over(self):
        self.archive.unlink(missing_ok=True)
        metadata.frontends(REQUEST, self.source, self.built, self.archive)

    def test_a_release_takes_the_output_of_the_frontends(self):
        (self.built / "public/build/admin/old.js").unlink()
        self.write(self.built, "public/build/admin/new.js", "new")
        self.write(self.built, MAPS + "/admin/new.js.map", "map")
        self.write(self.built, "storage/private-source-maps/other/admin/x.js.map", "other version")
        self.write(self.built, "web/node_modules/tool/index.js", "tool")
        self.write(self.built, "web/dist/index.html", "page")
        os.link(self.built / "web/dist/index.html", self.built / "web/dist/404.html")
        (self.built / "web/dist/latest").symlink_to("index.html")
        self.write(self.built, ".env", "VITE_NAME='x'\n")
        self.hand_over()
        self.take()
        expected = self.files(self.source)
        del expected["public/build/admin/old.js"]
        expected.update({"public/build/admin/new.js": "new", MAPS + "/admin/new.js.map": "map",
                         "web/dist/index.html": "page", "web/dist/404.html": "page"})
        self.assertEqual(expected, self.files(self.work))

    def test_a_release_compiles_the_snapshot_of_a_file_that_the_frontends_rewrite(self):
        for tree in (self.source, self.built, self.work):
            self.write(tree, "web/embed.go", "package web\n\nvar (\n\t//go:embed all:dist portals/*/portal.json\n\tfiles embed.FS\n)\n\n"
                       "//go:embed \"a b.txt\" `c d.txt`\nvar texts embed.FS\n")
            self.write(tree, "web/dist/.gitkeep", "")
            self.write(tree, "web/dist/index.html", "committed")
            self.write(tree, "web/portals/admin/portal.json", "{}")
            self.write(tree, "web/a b.txt", "text")
            self.write(tree, "web/c d.txt", "text")
            self.write(tree, "web/src/routes.gen.ts", "committed")
        # Nothing embeds the generated source. A build empties its output folder first.
        self.write(self.built, "web/src/routes.gen.ts", "generated")
        (self.built / "web/dist/.gitkeep").unlink()
        self.hand_over()
        self.take()
        self.assertEqual(self.files(self.source), self.files(self.work))
        for name in ("web/dist/index.html", "web/portals/admin/portal.json", "web/a b.txt", "web/c d.txt"):
            with self.subTest(name=name):
                before = (self.built / name).read_text()
                self.write(self.built, name, "built")
                with self.assertRaises(DeployError) as caught:
                    self.hand_over()
                self.assertEqual("frontend_changed_sources", caught.exception.code)
                self.assertIn(f'"{name}"', caught.exception.detail)
                self.assertIn("web/embed.go embeds this file", caught.exception.detail)
                self.assertIn("git rm --cached", caught.exception.detail)
                self.write(self.built, name, before)

    def test_a_build_that_writes_elsewhere_is_refused_instead_of_losing_the_file(self):
        def replace_link():
            (self.built / "latest").unlink()
            (self.built / "latest").symlink_to("web")
        for name, change in (("cmd/artisan/main.go", lambda: self.write(self.built, "cmd/artisan/main.go", "package main\nfunc init() {}\n")),
                             ("internal/added.go", lambda: self.write(self.built, "internal/added.go", "package internal\n")),
                             ("go.mod", lambda: (self.built / "go.mod").unlink()), ("latest", replace_link)):
            with self.subTest(name=name):
                before = self.files(self.built)
                change()
                with self.assertRaises(DeployError) as caught:
                    self.hand_over()
                self.assertEqual("frontend_changed_sources", caught.exception.code)
                self.assertIn(f'"{name}"', caught.exception.detail)
                self.assertFalse(self.archive.exists())
                (self.built / "internal/added.go").unlink(missing_ok=True)
                (self.built / "latest").unlink()
                (self.built / "latest").symlink_to("cmd")
                for path, content in before.items():
                    self.write(self.built, path, content)

    def member(self, name, kind=tarfile.REGTYPE, content=b"package main\n", target=""):
        info = tarfile.TarInfo(name)
        info.type, info.linkname = kind, target
        info.size = len(content) if kind == tarfile.REGTYPE else 0
        return info, content

    def pack(self, members):
        with tarfile.open(self.archive, "w") as archive:
            for info, content in members:
                archive.addfile(info, io.BytesIO(content) if info.size else None)

    def test_nothing_that_the_packages_hand_over_reaches_the_sources_of_the_release(self):
        member = self.member
        (self.work / "web/shared").symlink_to("../cmd")
        original = self.files(self.work)
        for members in ([member("cmd/artisan/main.go")], [member("public/../cmd/artisan/main.go")], [member("../outside")],
                        [member(str(self.root / "outside"))], [member("storage/private-source-maps/other/x.map")], [member("public-x/a.js")],
                        [member("public/link", tarfile.SYMTYPE, target="../cmd"), member("public/link/artisan/evil.go")],
                        [member("public/hard", tarfile.LNKTYPE, target="../go.mod")], [member("public/pipe", tarfile.FIFOTYPE)],
                        [member("public/twice.js"), member("public/twice.js", content=b"other")],
                        [member("web/package.json")], [member("web/shared/artisan/added.txt")], [member("web/node_modules/.bin/tool")],
                        [member("web/link", tarfile.SYMTYPE, target="../cmd")], [member("web/empty", tarfile.DIRTYPE)],
                        [member("public/added.go")], [member("public/embed.go")], [member("public/shim.S")], [member("public/lib.syso")]):
            with self.subTest(names=[info.name for info, _ in members]):
                self.pack(members)
                with self.assertRaises(DeployError):
                    self.take()
                changed = {name: content for name, content in self.files(self.work).items() if not name.startswith("public/")}
                self.assertEqual({name: content for name, content in original.items() if not name.startswith("public/")}, changed)
                self.assertFalse((self.root / "outside").exists())
                self.assertFalse(any(path.is_symlink() for path in (self.work / "public").rglob("*")))
                self.assertFalse(any((self.work / "web" / name).exists() for name in ("node_modules", "empty", "link")))

    def test_an_archive_that_is_no_file_is_refused_without_reading_it(self):
        os.mkfifo(self.archive)
        with self.assertRaises(DeployError):
            self.take()

    def test_a_package_cannot_change_or_join_a_go_package_below_the_frontends(self):
        for tree in (self.source, self.work):
            self.write(tree, "web/embed.go", "package web\n")
        for name in ("web/init.go", "web/shim.s"):
            with self.subTest(name=name):
                self.pack([self.member("public/embed.go", content=b"package public\n"), self.member(name)])
                with self.assertRaises(DeployError) as caught:
                    self.take()
                self.assertEqual("frontend_changed_sources", caught.exception.code)
                self.assertIn(f'"{name}"', caught.exception.detail)
                (self.work / name).unlink()

    def test_a_download_that_looks_like_a_source_stays_a_download(self):
        for name in ("public/downloads/example.c", "public/downloads/model.m", "public/downloads/driver.h"):
            self.write(self.built, name, "example")
        self.hand_over()
        self.take()
        self.assertEqual("example", (self.work / "public/downloads/model.m").read_text())

    def test_an_output_beyond_the_size_of_a_release_is_refused_before_it_is_written(self):
        self.pack([self.member("public/large.bin", content=b"x" * 64)])
        with patch("release.MAX_EXPANDED_BYTES", 32), self.assertRaises(DeployError) as caught:
            self.take()
        self.assertEqual("artifact_expansion", caught.exception.code)
        self.assertFalse((self.work / "public/large.bin").exists())

    def test_a_go_source_of_the_snapshot_cannot_be_removed(self):
        (self.built / "public/embed.go").unlink()
        self.hand_over()
        with self.assertRaises(DeployError) as caught:
            self.take()
        self.assertEqual("frontend_changed_sources", caught.exception.code)
        self.assertIn('"public/embed.go"', caught.exception.detail)

    def test_an_unchanged_go_source_among_the_public_files_stays(self):
        self.hand_over()
        self.take()
        self.assertEqual(self.files(self.source), self.files(self.work))

    def test_a_refusal_is_one_line_without_a_traceback(self):
        request = self.root / "request.json"
        request.write_text(json.dumps(REQUEST))
        self.write(self.built, "go.mod", "module changed\n")
        with patch.object(sys, "argv", ["build_metadata.py", "frontends", str(request), str(self.source), str(self.built), str(self.archive)]), \
                self.assertRaises(SystemExit) as caught:
            runpy.run_path(metadata.__file__, run_name="__main__")
        self.assertRegex(caught.exception.code, r'^frontend_changed_sources: The frontend build changed "go\.mod"\.')

    def test_the_go_build_takes_the_output_of_the_frontends_and_runs_no_package(self):
        frontends, release = ([line for line in (Path(metadata.__file__).parent / name).read_text().splitlines() if not line.startswith("#")]
                              for name in ("build_frontends.sh", "build.sh"))
        self.assertTrue(any(line.strip().startswith("npm ci ") for line in frontends))
        self.assertFalse(any("npm" in line for line in release))
        self.assertFalse(any("go build" in line for line in frontends))
        self.assertTrue(frontends[-1].endswith('build_metadata.py frontends /request.json /src "$work" /frontends/frontends.tar'))
        steps = [next(number for number, line in enumerate(release) if part in line)
                 for part in ("cp -RP /src/.", 'take-frontends /request.json /frontends/frontends.tar /src "$work"', "go build")]
        self.assertEqual(sorted(steps), steps)


if __name__ == "__main__":
    unittest.main()
