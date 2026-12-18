"""Read-only inventory of both module graphs, locked npm packages and build tools."""
import concurrent.futures
import json
import os
from pathlib import Path
import re
import subprocess
from urllib.parse import quote
from urllib.request import Request, urlopen


def go(directory, *args):
    return subprocess.check_output(["go", *args], cwd=directory, text=True, timeout=300)


def objects(text):
    decoder = json.JSONDecoder()
    pos = 0
    while pos < len(text):
        if text[pos].isspace():
            pos += 1
            continue
        item, pos = decoder.raw_decode(text, pos)
        if item.get("Error"):
            raise ValueError(item["Error"])
        yield item


def patch_for(old, versions):
    match = re.fullmatch(r"(v?\d+\.\d+\.)(\d+)", old)
    if not match:
        return ""
    prefix, patch = match.groups()
    candidates = [int(v[len(prefix):]) for v in versions
                  if v.startswith(prefix) and v[len(prefix):].isdigit()]
    best = max(candidates, default=0)
    return prefix + str(best) if best > int(patch) else ""


def entry(project, scope, name, current, latest="", **extra):
    return dict(project=project, scope=scope, name=name, current=current,
                available=latest if latest and latest != current else "", **extra)


def module_row(project, scope, module, versions=()):
    current = module["Version"]
    return entry(project, scope, module["Path"], current, module.get("Update", {}).get("Version"),
                 patch=patch_for(current, versions), deprecated=module.get("Deprecated", ""),
                 retracted=" ".join(module.get("Retracted", [])),
                 replaced=bool(module.get("Replace")))


def go_inventory(directory):
    manifest = json.loads(go(directory, "mod", "edit", "-json"))
    declared = {v["Path"]: "indirect" if v.get("Indirect") else "direct"
                for v in manifest["Require"]}

    def query(*args):
        return objects(go(directory, "list", "-mod=readonly", "-m", "-json", *args))

    graph = list(query("-u", "-retracted", "all"))
    # A newer minor can hide a patch. -versions excludes retracted releases by default.
    versions = {m["Path"]: m.get("Versions", []) for m in query("-versions", *declared)}
    if declared.keys() != versions.keys() or declared.keys() - {m["Path"] for m in graph}:
        raise ValueError(f"Incomplete {directory} module inventory")
    for m in graph:
        if not m.get("Main"):
            yield module_row(directory, declared.get(m["Path"], "graph-only"), m,
                             versions.get(m["Path"], []))
    series = manifest["Go"].rsplit(".", 1)[0]
    patch, latest = query("go@" + series, "go@latest")
    yield entry(directory, "runtime", "go", manifest["Go"], latest["Version"],
                series_latest=patch["Version"], selected=go(directory, "env", "GOVERSION").strip())


def tools():
    pins = dict(line.split("=") for line in Path("scripts/maintenance/tools.env").read_text().splitlines())
    names = {"GOVULNCHECK_VERSION": "golang.org/x/vuln",
             "CYCLONEDX_VERSION": "github.com/CycloneDX/cyclonedx-gomod",
             "GITLEAKS_VERSION": "github.com/zricethezav/gitleaks/v8"}
    for key, module in names.items():
        info = go("transport", "list", "-mod=readonly", "-m", "-u", "-retracted", "-json",
                  module + "@" + pins[key])
        yield module_row("maintenance", "tool", json.loads(info))


def fetch(url):
    request = Request(url, headers={"Accept": "application/vnd.npm.install-v1+json, application/json"})
    with urlopen(request, timeout=45) as response:
        return json.load(response)


def npm_inventory():
    packages = json.loads(Path("package-lock.json").read_text())["packages"]
    root = packages[""]
    names = {path.split("node_modules/")[-1] for path in packages if path}

    def lookup(name):
        data = fetch("https://registry.npmjs.org/" + quote(name, safe="@"))
        latest = data["dist-tags"]["latest"]
        return name, (latest, {v: p.get("deprecated", "") for v, p in data["versions"].items()})

    with concurrent.futures.ThreadPoolExecutor(max_workers=6) as pool:
        metadata = dict(pool.map(lookup, sorted(names)))
    for path, package in packages.items():
        if not path:
            continue
        name = path.split("node_modules/")[-1]
        scope = "indirect"
        if path == "node_modules/" + name:
            if name in root["dependencies"]:
                scope = "direct"
            elif name in root["devDependencies"]:
                scope = "dev"
        latest, versions = metadata[name]
        version = package["version"]
        yield entry("web", scope, name, version, latest, deprecated=versions[version],
                    patch=patch_for(version, versions))
    node = Path(".node-version").read_text().strip()
    releases = [item["version"][1:] for item in fetch("https://nodejs.org/dist/index.json")
                if re.fullmatch(r"v\d+\.\d+\.\d+", item["version"])]
    same_major = next(v for v in releases if v.split(".")[0] == node.split(".")[0])
    yield entry("web", "runtime", "node", node, releases[0], series_latest=same_major,
                selected=subprocess.check_output(["node", "--version"], text=True).strip())


def blocking(row):
    return bool(row.get("retracted")) and row["scope"] != "graph-only"


def main():
    out = Path(os.environ["REPORT_DIR"])
    out.mkdir(parents=True, exist_ok=True)
    rows = [*go_inventory("cli"), *go_inventory("transport"), *tools(), *npm_inventory()]
    lines = []
    for project in ("cli", "transport", "web", "maintenance"):
        subset = [r for r in rows if r["project"] == project]
        counts = []
        for scope in ("direct", "dev", "indirect", "graph-only", "runtime", "tool"):
            group = [r for r in subset if r["scope"] == scope]
            if group:
                counts.append(f'{scope} {sum(bool(r["available"]) for r in group)}/{len(group)}')
        lines.append(f"{project} updates  " + ", ".join(counts))
        for r in subset:
            label = f'  [{r["scope"]}] {r["name"]}@{r["current"]}'
            if r["scope"] == "runtime":
                lines.append(f'{label}  selected {r["selected"]}, current series {r["series_latest"]}')
            if r["available"] and r["scope"] not in ("indirect", "graph-only"):
                lines.append(f'{label} -> {r["available"]}')
            for key in ("retracted", "deprecated", "replaced"):
                if r.get(key):
                    lines.append(f'{label}  {key} {json.dumps(r[key])}')
    (out / "dependencies.json").write_text(json.dumps(rows, indent=2) + "\n")
    (out / "dependencies.txt").write_text("\n".join(lines) + "\n")
    print(*lines, sep="\n")
    print(f"Full inventory and same-line patches in {out}/dependencies.json")
    if any(map(blocking, rows)):
        raise SystemExit("Review retracted requirements or tools before release")


if __name__ == "__main__":
    main()
