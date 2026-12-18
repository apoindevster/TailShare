"""Time production browser transfers and the existing Go sender benchmarks."""
import json
import math
import os
from pathlib import Path
import platform
import re
from statistics import median
import subprocess
import sys

SCHEMA = "tailshare-go8-500ms-chromium-32MiB-v1"
BENCHES = ("PickerFilter", "PickerFirstFilter", "Catalog/1000", "Catalog/9800",
           "Stream/16MiB", "Stream/16MiB-half-resume", "Stream/1GiB")
BROWSER = "Chromium MiB/s"
LIMITS = {f"{bench} {unit}": limit for bench in BENCHES
          for unit, limit in (("ns/op", 20), ("B/op", 15))}
LIMITS[BROWSER] = -15


def medians(samples, count):
    if samples.keys() != LIMITS.keys() or type(count) is not int or count < 3:
        raise ValueError("Missing workloads or too few samples")
    for name, values in samples.items():
        if len(values) != (3 if name == BROWSER else count) or any(
                type(x) not in (int, float) or not math.isfinite(x) or x <= 0 for x in values):
            raise ValueError(f"Invalid measurements for {name}")
    return {name: median(values) for name, values in samples.items()}


def collect(directory, count):
    samples = {key: [] for key in LIMITS}
    log = (directory / "components.log").read_text()
    for line in log.splitlines():
        if not line.startswith("Benchmark"):
            continue
        fields = line.split()
        bench = fields[0].removeprefix("Benchmark").removesuffix("-8")
        for unit in ("ns/op", "B/op"):
            samples[f"{bench} {unit}"].append(float(fields[fields.index(unit) - 1]))
    browser = (directory / "browser.log").read_text()
    samples[BROWSER] = [float(x) for x in re.findall(
        r"32 MiB native to Chromium, sample \d+: [\d.]+ ms, ([\d.]+) MiB/s", browser)]
    cpu = re.search(r"^cpu: (.+)", log, re.M)
    return dict(schema=SCHEMA, platform=platform.system() + "/" + platform.machine(),
                cpu=cpu.group(1).strip() if cpu else platform.machine(),
                go=subprocess.check_output(["go", "env", "GOVERSION"], cwd="cli", text=True).strip(),
                count=count, samples=samples, median=medians(samples, count))


def compare(base, current):
    for run in (base, current):
        if run["schema"] != SCHEMA or run["median"] != medians(run["samples"], run["count"]):
            raise ValueError("Invalid workload or inconsistent benchmark medians")
    if any(base[k] != current[k] for k in ("platform", "cpu")):
        raise ValueError("Different hardware. Measure a reference on this host and set BASELINE")
    lines = [f'{base["go"]} vs {current["go"]} on {current["cpu"]}']
    failures = []
    for name, limit in LIMITS.items():
        old, new = base["median"][name], current["median"][name]
        delta = (new - old) * 100 / old
        failed = (delta < limit if limit < 0 else delta > limit) and not math.isclose(delta, limit)
        if failed:
            failures.append(name)
        lines.append(f'{name:35} {old:12g} -> {new:12g} {delta:+7.2f}%  limit {limit:+d}%  '
                     f'{"FAIL" if failed else "pass"}')
    return failures, "\n".join(lines) + "\n"


def measure(out):
    count = int(os.environ["SAMPLES"])
    if count < 3:
        raise ValueError("Set SAMPLES to at least 3")
    env = dict(os.environ, GOMAXPROCS="8")
    with (out / "components.log").open("w") as log:
        subprocess.run(["go", "test", "-mod=readonly", "-run", "^$", "-benchmem", "-p=1",
                        "-bench", "^Benchmark(PickerFirstFilter|PickerFilter|Catalog|Stream)$",
                        "-benchtime=500ms", f"-count={count}", "./..."],
                       cwd="cli", env=env, stdout=log, check=True)
    env.update(TAILSHARE_BROWSER_TEST="1", TAILSHARE_BROWSER_PERF="1")
    with (out / "browser.log").open("w") as log:
        subprocess.run(["go", "test", "-mod=readonly", "-count=1", "-timeout=150s",
                        "-v", "-run", "^TestBrowser$", "./internal/share"],
                       cwd="cli", env=env, stdout=log, check=True)
    return collect(out, count)


if __name__ == "__main__":
    directory = Path(os.environ["REPORT_DIR"]) / "benchmark"
    directory.mkdir(parents=True, exist_ok=True)
    current = directory / "current.json"
    baseline = Path(os.environ["BASELINE"])
    if current.resolve() == baseline.resolve():
        raise SystemExit("Use a separate path for the reference")
    if sys.argv[1] == "measure":
        current.unlink(missing_ok=True)
        current.write_text(json.dumps(measure(directory), indent=2) + "\n")
        print(f"Measurements in {current}")
    else:
        failed, report = compare(json.loads(baseline.read_text()), json.loads(current.read_text()))
        print(report, end="")
        (directory / "comparison.txt").write_text(report)
        sys.exit(int(bool(failed)))
