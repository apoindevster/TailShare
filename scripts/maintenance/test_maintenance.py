import copy
from contextlib import chdir
import json
import math
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import artifacts
import dependencies
import performance
import propose


class InventoryTests(unittest.TestCase):
    def test_patch_on_current_line(self):
        versions = ["v1.4.1", "v1.4.9", "v1.4.10", "v1.4.11-rc.1", "v1.5.1"]
        self.assertEqual(dependencies.patch_for("v1.4.2", versions), "v1.4.10")
        self.assertEqual(dependencies.patch_for("v1.4.10", versions), "")
        self.assertEqual(dependencies.patch_for("v0.0.0-20250101-abc", versions), "")

    def test_incomplete_go_query_fails(self):
        with self.assertRaises(ValueError):
            list(dependencies.objects('{"Path":"a"}\n{"Error":{"Err":"network"}}'))

    def test_retractions_block_required_modules_and_tools(self):
        record = dict(Path="example.org/module", Version="v1.1.0", Retracted=["withdrawn"],
                      Deprecated="use v2", Update={"Version": "v1.2.0"})
        for scope in ("direct", "indirect", "tool", "graph-only"):
            row = dependencies.module_row("cli", scope, record)
            self.assertEqual(row["deprecated"], "use v2")
            self.assertEqual(row["available"], "v1.2.0")
            self.assertEqual(dependencies.blocking(row), scope != "graph-only")

    def test_optional_development_packages_are_excluded(self):
        lock = {"packages": {"": {}, "node_modules/a": {"version": "1"},
                             "node_modules/b": {"version": "2", "devOptional": True},
                             "node_modules/c": {"version": "3", "dev": True}}}
        with patch.object(Path, "read_text", return_value=json.dumps(lock)):
            self.assertEqual(artifacts.js_info(), {("a", "1")})


class ProposalTests(unittest.TestCase):
    def test_exact_versions_only(self):
        self.assertEqual(propose.parse("@x/y@1.2.3", {"@x/y"}, True), {"@x/y": "1.2.3"})
        self.assertEqual(propose.parse("go@1.28.1 x@v1.0.0", {"go", "x"})["go"], "1.28.1")
        for bad in ["x@latest", "x@../dir", "-u", "y@v1.0.0", "x@v1.0.0 x@v1.1.0"]:
            with self.subTest(spec=bad), self.assertRaises(ValueError):
                propose.parse(bad, {"x"})

    def test_snapshot_excludes_ignored_files_and_cannot_follow_links(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            dest = root / "copy"
            subprocess.run(["git", "init", "-q", "--template="], cwd=root, check=True)
            (root / ".gitignore").write_text("private\ncopy/\n")
            (root / "private").write_text("omitted")
            (root / "new file").write_text("uncommitted")
            with chdir(root):
                propose.snapshot(dest)
                self.assertEqual((dest / "new file").read_text(), "uncommitted")
                self.assertFalse((dest / "private").exists())
                self.assertFalse((dest / ".git").exists())
                (root / "link").symlink_to("private")
                with self.assertRaises(ValueError):
                    propose.snapshot(dest)

    def test_patch_only_contains_manifest_changes(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "go.mod").write_text("new\n")
            (root / "ignored").write_text("no\n")
            diff = propose.patch({"go.mod": ["old\n"]}, root)
            self.assertIn("--- a/go.mod\n+++ b/go.mod", diff)
            self.assertIn("-old\n+new\n", diff)
            self.assertNotIn("ignored", diff)

    def test_changed_proposal_has_local_revision_and_retains_failed_patch(self):
        # CycloneDX app mode cannot resolve the version in an unborn Git repo.
        run = subprocess.run

        def verify(cmd, **kwargs):
            if cmd[0] != "make":
                return run(cmd, **kwargs)
            checkout = dict(cwd=kwargs["cwd"], env=kwargs["env"], capture_output=True, check=True)
            run(["git", "rev-parse", "--verify", "HEAD"], **checkout)
            self.assertEqual(run(["git", "remote"], **checkout).stdout, b"")
            return subprocess.CompletedProcess(cmd, 1)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "scratch"
            root.mkdir()
            (root / "package.json").write_text("old\n")
            baseline = Path(tmp) / "baseline.json"
            baseline.write_text("{}")
            with (patch.dict(os.environ, BASELINE=str(baseline)),
                  patch.object(propose, "MANIFESTS", ("package.json",)),
                  patch.object(propose, "snapshot"),
                  patch.object(propose, "update", side_effect=lambda *args:
                               (root / "package.json").write_text("new\n")),
                  patch.object(subprocess, "run", side_effect=verify)):
                result = propose.propose(Path(tmp), root, "", "x@1.0.0")
            self.assertEqual(result, "FAILED")
            self.assertIn("+new", (Path(tmp) / "update.patch").read_text())


class BenchmarkTests(unittest.TestCase):
    def setUp(self):
        samples = {key: [100, 101, 75] for key in performance.LIMITS}
        self.base = dict(schema=performance.SCHEMA, platform="linux", cpu="example", go="go",
                         samples=samples, count=3, median=performance.medians(samples, 3))

    def test_exact_limits_and_regressions_in_both_directions(self):
        for extra in (0, 1):
            new = copy.deepcopy(self.base)
            for key, limit in performance.LIMITS.items():
                change = limit + (extra if limit > 0 else -extra)
                new["samples"][key] = [100 + change] * 3
            new["median"] = performance.medians(new["samples"], 3)
            failed, _ = performance.compare(self.base, new)
            self.assertEqual(failed, list(performance.LIMITS) if extra else [])

    def test_reject_missing_nonfinite_or_stale_evidence(self):
        for case in ("missing", "nan", "cpu", "median", "schema"):
            new = copy.deepcopy(self.base)
            if case == "missing":
                new["samples"].pop(performance.BROWSER)
            elif case == "nan":
                new["samples"][performance.BROWSER][1] = math.nan
            elif case == "median":
                new["median"][performance.BROWSER] = 101
            else:
                new[case] = "other"
            with self.subTest(case=case), self.assertRaises(ValueError):
                performance.compare(self.base, new)


class ArtifactTests(unittest.TestCase):
    def test_wasm_fail_closed(self):
        data = (b"\0asm\x01\0\0\0" + artifacts.START +
                b"path\ttailshare/transport\nmod\ttailshare/transport\t(devel)\t\n"
                b"dep\tgithub.com/tailscale/tailcat\tv1.0.0\th1:example\n"
                b"build\t-tags=tags\nbuild\tGOOS=js\nbuild\tGOARCH=wasm\n" +
                artifacts.END + b"Go cmd/compile\x08go1.27.5")
        self.assertEqual(artifacts.wasm_info(data, "go1.27.5", "tags")["std"], "go1.27.5")
        for bad in (data[:-1], data + artifacts.START, data.replace(b"tags=", b"old="),
                    data.replace(b"dep\t", b"=>\t"), data.replace(artifacts.END, b"")):
            with self.assertRaises(ValueError):
                artifacts.wasm_info(bad, "go1.27.5", "tags")

    def test_inventory_must_match_artifact_and_modules(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "binary"
            path.write_bytes(b"release")
            bom = dict(bomFormat="CycloneDX", specVersion="1.6",
                       components=[dict(name="std", version="go1")],
                       metadata=dict(properties=[dict(name="cdx:gomod:binary:hash:SHA-256",
                                                      value=artifacts.sha256(path))]))
            artifacts.check_go(bom, path, {"std": "go1"})
            with self.assertRaises(ValueError):
                artifacts.check_go(bom, path, {"std": "go1", "other": "v1"})
            path.write_bytes(b"different")
            with self.assertRaises(ValueError):
                artifacts.check_go(bom, path, {"std": "go1"})


if __name__ == "__main__":
    unittest.main()
