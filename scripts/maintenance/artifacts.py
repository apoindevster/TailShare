"""Match inventories and release archives to the actual shipping binaries."""
import gzip
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import zipfile

BUILD = Path("cli/.build")
WASM = Path("transport/.build/tailcat.wasm")
TOOLS = Path(".maintenance/tools").resolve()
TARGETS = [f"tailshare-{system}-{arch}" for system in ("linux", "darwin", "windows")
           for arch in ("amd64", "arm64")]
# Go cmd/go/internal/modload frames runtime/debug.BuildInfo with these markers.
START = bytes.fromhex("3077af0c9274080241e1c107e6d618e6")
END = bytes.fromhex("f932433186182072008242104116d8f2")


def sha256(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def native(target):
    return BUILD / (target + (".exe" if "-windows-" in target else ""))


def wasm_info(data, compiler, tags):
    # go version -m and govulncheck cannot parse a WASM container. Check both
    # its producers record and the linked module table, failing on format drift.
    version = compiler.encode()
    if (not data.startswith(b"\0asm\x01\0\0\0") or data.count(START) != 1 or data.count(END) != 1
            or b"Go cmd/compile" + bytes([len(version)]) + version not in data):
        raise ValueError("Missing or inconsistent Go WASM build information")
    info, end, _ = data.split(START)[1].partition(END)
    rows = info.decode().splitlines()
    if (not end or rows[:2] != ["path\ttailshare/transport", "mod\ttailshare/transport\t(devel)\t"]
            or not {"build\tGOARCH=wasm", "build\tGOOS=js", "build\t-tags=" + tags} <= set(rows)):
        raise ValueError("Wrong WASM entry point or build flags")
    modules = {}
    for line in rows[2:]:
        if line.startswith("build\t"):
            continue
        kind, name, version, checksum = line.split("\t")
        if kind != "dep" or name in modules or not version or not checksum.startswith("h1:"):
            raise ValueError("Unexpected or replaced WASM module")
        modules[name] = version
    if "github.com/tailscale/tailcat" not in modules:
        raise ValueError("Missing Tailcat dependency")
    return {"std": compiler, **modules}


def shipping_wasm():
    data = WASM.read_bytes()
    compressed, = Path("dist/transport").glob("tailcat-*.wasm.gz")
    if gzip.decompress(compressed.read_bytes()) != data:
        raise ValueError("Site does not contain the scanned WASM")
    compiler = subprocess.check_output(["go", "env", "GOVERSION"], text=True, cwd="transport").strip()
    return wasm_info(data, compiler, Path("transport/build-tags.txt").read_text().strip())


def write_extract():
    # The pinned govulncheck accepts its extract protocol for binary input.
    # No symbol table is claimed. Use -scan=module and scan tagged source separately.
    linked = shipping_wasm()
    compiler = linked.pop("std")
    print(json.dumps({"name": "govulncheck-extract", "version": "0.1.0"}))
    print(json.dumps({"path": "tailshare/transport", "goVersion": compiler,
                      "goos": "js", "goarch": "wasm",
                      "modules": [{"Path": name, "Version": v} for name, v in linked.items()]}))


def native_info(binary):
    info = json.loads(subprocess.check_output(["go", "version", "-m", "-json", binary.resolve()], cwd="cli"))
    if any(m.get("Replace") for m in info["Deps"]):
        raise ValueError("Review linked module replacements before releasing")
    return {"std": info["GoVersion"], **{m["Path"]: m["Version"] for m in info["Deps"]}}


def validate(bom, linked, version):
    if bom["bomFormat"] != "CycloneDX" or bom["specVersion"] != version:
        raise ValueError("Unexpected SBOM format")
    listed = {(c["name"], c["version"]) for c in bom["components"]}
    if not linked or linked != listed:
        raise ValueError(f"SBOM dependency mismatch: {sorted(linked ^ listed)}")


def check_go(bom, binary, linked):
    validate(bom, set(linked.items()), "1.6")
    props = {p["name"]: p["value"] for p in bom["metadata"]["properties"]}
    if props["cdx:gomod:binary:hash:SHA-256"] != sha256(binary):
        raise ValueError(f"Wrong binary digest for {binary}")


def js_info():
    lock = json.loads(Path("package-lock.json").read_text())
    return {(p.split("node_modules/")[-1], m["version"]) for p, m in lock["packages"].items()
            if p and not (m.get("dev") or m.get("devOptional"))}


def generate(out):
    out.mkdir(parents=True, exist_ok=True)
    flags = ["-std", "-json", "-output-version", "1.6"]
    tool = TOOLS / "cyclonedx-gomod"
    for target in TARGETS:
        binary = native(target)
        report = out / (target + ".cdx.json")
        # The stripped release builds deliberately omit local VCS metadata.
        subprocess.run([tool, "bin", *flags, "-version", "sha256-" + sha256(binary),
                        "-output", report, binary], check=True)
        check_go(json.loads(report.read_text()), binary, native_info(binary))
        print(f"Verified {report}")

    tags = Path("transport/build-tags.txt").read_text().strip()
    env = dict(os.environ, GOOS="js", GOARCH="wasm", CGO_ENABLED="0", GOFLAGS="-mod=readonly -tags=" + tags)
    bom = json.loads(subprocess.check_output([tool, "app", *flags, "."], cwd="transport", env=env))
    bom["metadata"].setdefault("properties", []).append(
        {"name": "cdx:gomod:binary:hash:SHA-256", "value": sha256(WASM)})
    check_go(bom, WASM, shipping_wasm())
    (out / "tailcat-wasm.cdx.json").write_text(json.dumps(bom, indent=2) + "\n")
    js = json.loads(subprocess.check_output(["npm", "sbom", "--omit=dev", "--package-lock-only",
                                            "--sbom-format=cyclonedx"]))
    # npm takes this display name from the checkout directory, which may be private.
    js["metadata"]["component"]["name"] = "tailshare"
    validate(js, js_info(), "1.5")
    (out / "tailshare-web.cdx.json").write_text(json.dumps(js, indent=2) + "\n")
    print(f"Verified WASM and npm inventories in {out}")


def stage(out):
    root = Path(".maintenance/releases")
    root.mkdir(parents=True, exist_ok=True)
    subprocess.run(["sha256sum", "--quiet", "--check", "--strict",
                    out.parent / "security/scanned.sha256"], check=True)
    subprocess.run(["sha256sum", "--check", "--strict", "SHA256SUMS"], cwd=BUILD, check=True)
    with tempfile.TemporaryDirectory(dir=root) as tmp:
        dest = Path(tmp) / "release"
        dest.mkdir()
        for target in TARGETS:
            windows = "-windows-" in target
            archive = target + (".zip" if windows else ".tar.gz")
            shutil.copyfile(BUILD / archive, dest / archive)
            binary = native(target)
            with (zipfile.ZipFile(dest / archive) if windows else tarfile.open(dest / archive)) as package:
                data = package.read(target + "/tailshare.exe") if windows else package.extractfile(
                    target + "/tailshare").read()
            if hashlib.sha256(data).hexdigest() != sha256(binary):
                raise ValueError(f"Unexpected executable in {archive}")
            check_go(json.loads((out / (target + ".cdx.json")).read_text()), binary, native_info(binary))
        check_go(json.loads((out / "tailcat-wasm.cdx.json").read_text()), WASM, shipping_wasm())
        validate(json.loads((out / "tailshare-web.cdx.json").read_text()), js_info(), "1.5")
        for name in [*TARGETS, "tailcat-wasm", "tailshare-web"]:
            shutil.copyfile(out / (name + ".cdx.json"), dest / (name + ".cdx.json"))
        subprocess.run(["tar", "--sort=name", "--owner=0", "--group=0", "--numeric-owner", "--mtime=@0",
                        "-czf", dest / "tailshare-web.tar.gz", "-C", "dist", "."], check=True)
        sums = "".join(f"{sha256(f)}  {f.name}\n" for f in sorted(dest.iterdir()))
        (dest / "SHA256SUMS").write_text(sums)
        subprocess.run(["sha256sum", "--check", "--strict", "SHA256SUMS"], cwd=dest, check=True)
        final = root / ("tailshare-" + hashlib.sha256(sums.encode()).hexdigest()[:16])
        dest.rename(final)
        print(f"Local release staged in {final}")


if __name__ == "__main__":
    if sys.argv[1] == "extract":
        write_extract()
    else:
        {"sbom": generate, "release": stage}[sys.argv[1]](Path(os.environ["REPORT_DIR"]) / "sbom")
