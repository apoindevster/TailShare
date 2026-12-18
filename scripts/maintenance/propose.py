"""Verify exact dependency changes in a disposable copy, leaving a reviewable patch."""
import difflib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

MODULES = ("cli", "transport")
MANIFESTS = ("package.json", "package-lock.json", "public/THIRD_PARTY_LICENSES.txt",
             "public/transport/LICENSE.go", *(f"{d}/go.{ext}" for d in MODULES for ext in ("mod", "sum")))


def snapshot(dest):
    # Read the working files, including edits and new tests. Never follow links
    # out of the checkout or copy ignored build outputs, local state or .git.
    names = subprocess.check_output(["git", "ls-files", "-co", "--exclude-standard", "-z"])
    for raw in names.split(b"\0"):
        if not raw:
            continue
        path = Path(os.fsdecode(raw))
        if path.is_symlink() or any(p.is_symlink() for p in path.parents):
            raise ValueError(f"Unsafe source symlink {path}")
        if not path.exists():  # tracked deletion
            continue
        if not path.is_file():
            raise ValueError(f"Expected a regular source file at {path}")
        target = dest / path
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(path, target)


def parse(specs, allowed, npm=False):
    result = {}
    for spec in specs.split():
        name, _, version = spec.rpartition("@")
        prefix = "" if npm or name == "go" else "v"
        if (name not in allowed or name.startswith("-") or name in result or
                not re.fullmatch(prefix + r"\d+\.\d+\.\d+(?:[-+][A-Za-z0-9.-]+)?", version)):
            raise ValueError(f"Expected an existing dependency and one exact version, got {spec!r}")
        result[name] = version
    return result


def requirements(directory):
    data = json.loads(subprocess.check_output(["go", "mod", "edit", "-json"], cwd=directory))
    return {"go": data["Go"], **{r["Path"]: r["Version"] for r in data["Require"]}}


def update(root, modules, npm, log):
    package = json.loads((root / "package.json").read_text())
    declared = {d: requirements(root / d) for d in MODULES}
    go_requests = parse(modules, set().union(*declared.values()))
    js_requests = parse(npm, package["dependencies"] | package["devDependencies"], npm=True)

    def run(cwd, *cmd):
        subprocess.run(cmd, cwd=cwd, check=True, stdout=log, stderr=subprocess.STDOUT)

    for directory, before in declared.items():
        wanted = {k: v for k, v in go_requests.items() if k in before}
        if not wanted:
            continue
        run(root / directory, "go", "get", *(f"{k}@{v}" for k, v in wanted.items()))
        run(root / directory, "go", "mod", "tidy")
        if not wanted.items() <= requirements(root / directory).items():
            raise ValueError(f"Go resolved different versions in {directory}")
    if js_requests:
        for name, version in js_requests.items():
            group = "dependencies" if name in package["dependencies"] else "devDependencies"
            package[group][name] = version
        (root / "package.json").write_text(json.dumps(package, indent=2) + "\n")
        run(root, "npm", "install", "--package-lock-only", "--ignore-scripts", "--no-audit", "--no-fund")
        lock = json.loads((root / "package-lock.json").read_text())["packages"]
        for name, version in js_requests.items():
            if lock[f"node_modules/{name}"]["version"] != version:
                raise ValueError(f"npm resolved a different version of {name}")


def patch(before, root):
    return "".join(line for name, original in before.items()
                   for line in difflib.unified_diff(original, (root / name).read_text().splitlines(True),
                                                     "a/" + name, "b/" + name))


def propose(out, root, modules, npm):
    snapshot(root)
    before = {name: (root / name).read_text().splitlines(True) for name in MANIFESTS}
    (out / "request.txt").write_text(f"MODULES={modules}\nNPM={npm}\n")
    with (out / "update.log").open("w") as log:
        update(root, modules, npm, log)
    if not patch(before, root):
        return "UNCHANGED"
    # CycloneDX app mode needs a real HEAD to identify this build. Create a
    # disposable repository with no remotes, user identity, signing or hooks.
    git_env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    git_env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
    for args in (["init", "--quiet", "--template="], ["add", "--all"],
                 ["-c", "user.name=TailShare", "-c", "user.email=proposal@localhost.invalid",
                  "commit", "--quiet", "--no-gpg-sign", "-m", "Isolated dependency proposal"]):
        subprocess.run(["git", *args], cwd=root, env=git_env, check=True)
    (out / "update.patch").write_text(patch(before, root))
    env = {k: v for k, v in git_env.items() if k not in
           ("MAKEFLAGS", "MFLAGS", "MAKEOVERRIDES", "REPORT_DIR", "GOBIN", "MODULES", "NPM")}
    (root / ".maintenance").mkdir(exist_ok=True)
    env["BASELINE"] = ".maintenance/reference.json"
    shutil.copyfile(os.environ["BASELINE"], root / env["BASELINE"])
    env["GOTOOLCHAIN"] = "auto"
    with (out / "verify.log").open("w") as log:
        result = subprocess.run(["make", "-k", "verify"], cwd=root, env=env,
                                stdout=log, stderr=subprocess.STDOUT)
    (out / "update.patch").write_text(patch(before, root))
    reports = root / ".maintenance/reports"
    if reports.exists():
        shutil.copytree(reports, out / "reports")
    return "FAILED" if result.returncode else "PASSED"


def main():
    modules, npm = os.environ.get("MODULES", ""), os.environ.get("NPM", "")
    if not (modules.strip() or npm.strip()):
        raise SystemExit('Set MODULES="module@vX.Y.Z" and/or NPM="package@X.Y.Z"')
    directory = Path(".maintenance/proposals")
    directory.mkdir(parents=True, exist_ok=True)
    out = Path(tempfile.mkdtemp(dir=directory, prefix="update-"))
    print(f"Proposal in {out}", flush=True)
    status = "FAILED"
    (out / "status").write_text("UNVERIFIED\n")
    try:
        with tempfile.TemporaryDirectory(prefix="tailshare-") as tmp:
            status = propose(out, Path(tmp), modules, npm)
    except (ValueError, OSError, subprocess.CalledProcessError) as error:
        print(f"Proposal failed. {error}", file=sys.stderr)
    finally:
        (out / "status").write_text(status + "\n")
    print(status, out)
    return int(status == "FAILED")


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "snapshot":
        snapshot(Path(sys.argv[2]))
    else:
        sys.exit(main())
