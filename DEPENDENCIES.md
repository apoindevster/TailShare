# Maintaining TailShare dependencies

Use these commands at the repository root on Linux. The two programs are the native TailShare sender (CLI, daemon, TUI and SSH in one executable) and the browser client with its Go WASM transport. TailShare uses Tailcat relays. There is no torrent tracker to install.

## Setup

Use GNU Make 4.2+, Bash, Git, Python 3.11+, a C compiler for Go's race detector, GNU coreutils, binutils, tar, gzip and zip. Install Go with toolchain selection enabled for both module files. Use the Node version in [`.node-version`](.node-version) and npm 10+. Make uses that Node installation when it is already in NVM. Start with

```sh
nvm install
npm ci
npx playwright install --with-deps chromium firefox webkit
make help
```

Allow several GiB for build caches and temporary copies. Leave loopback port 4173 available. Web checks run a clean `npm ci --ignore-scripts` and replace the local `node_modules/` directory. Tool downloads, update checks, vulnerability data and npm audits need network access. Keep Go checksum verification enabled. The transfer fixtures use synthetic files and private loopback relays. The public relay and user service registration tests remain opt-in.

| Command | What it checks or produces |
| --- | --- |
| `make deps-check` | Go, Node, npm and scanner inventory, available updates, retractions and deprecations |
| `make security` | Secrets, npm advisories, Go source, six native executables and the shipping WASM |
| `make propose` | Exact Go and/or npm changes in a temporary copy, with a patch and verification logs |
| `make test-race` | Race-instrumented native test suites in both Go modules |
| `make test-integration` | Real daemon and CLI processes, private Tailcat transfers and five browser profiles |
| `make regression` | Local timing, allocation and browser throughput medians against a reviewed baseline |
| `make sbom` | Validated CycloneDX inventories for each native target, WASM and production npm packages |
| `make verify` | All release checks, including module integrity, vet, tests, scans and regression gates |
| `make release` | Full verification followed by local packaging and checksum validation |

Generated evidence defaults to `.maintenance/reports/`. Keep reports, logs, proposals and Playwright diagnostics private. They can include local paths or temporary test invitations. Deploy only the verified contents of `dist/`.

## Review and propose updates

Read `dependencies.txt` for the summary and `dependencies.json` for every entry and available same-line patches. The Go inventory distinguishes direct and explicit indirect requirements from modules present only in the broader build list. A graph-only warning can come from upstream tests. Check the binary inventories before assessing exposure. A retracted requirement or maintenance tool blocks verification. Other available versions and deprecations prompt review. Major Go versions with a different module path require a separate migration.

The npm inventory checks the public registry for every locked package, including platform-specific and development packages. It compares with the registry's latest tag. Go toolchains and Node include the current release line for comparison. Review scanner pins in [tools.env](scripts/maintenance/tools.env) separately from application dependencies.

Give `make propose` at least one existing dependency and an exact version. This example uses the CBOR and TypeScript versions already in the checkout, so it should return `UNCHANGED`. Substitute candidate versions from the inventory to test an upgrade.

```sh
make propose MODULES='github.com/fxamacker/cbor/v2@v2.10.0' NPM='typescript@7.1.2'
```

Either variable can be used alone. Separate multiple requests with spaces. Go updates apply to each module declaring that requirement. Use `MODULES='go@1.27.5'` to select an exact Go version in both modules. npm requests must be existing top-level dependencies or dev dependencies. Use small changes so failures are easy to attribute.

The command snapshots tracked and non-ignored untracked files, including local edits. It rejects symlinks and omits Git history and ignored state. It resolves the requested versions and creates a temporary Git revision inside the copy so CycloneDX can identify the build. There are no remotes. It runs `make -k verify` there and removes the copy afterwards. The copy isolates changes to files. Builds and tests still execute code as your user and share the usual Go and npm caches. Review dependency provenance first.

Look in the printed `.maintenance/proposals/update-…/` directory. Only `PASSED` means a changed proposal completed verification. `UNCHANGED` means there was no diff to test. A rejected, failed or interrupted proposal can have incomplete reports. Read `update.log`, `verify.log`, the reports and `update.patch` before applying anything. Check changes to indirect dependencies, notices and lockfiles. To apply a reviewed patch on a branch based on the same files, use

```sh
git apply --check "$proposal/update.patch"
git apply "$proposal/update.patch"
make verify
```

Set `proposal` to the printed directory first. No command applies a proposal automatically, creates a tag, pushes commits or publishes a release.

## Verification and security

- `make integrity` checks matching Node pins, CLI formatting, module tidiness, checksums, native vet and production-tagged WASM vet. `make test` runs Vitest, both Go suites and the maintenance self-tests. The production build includes TypeScript checking and the static bundle allowlist.
- `make test-integration` starts a packaged Linux daemon and runs independent CLI clients with disposable home, state, config and socket directories. A separate Go fixture runs the native sender with a private TLS DERP relay and Chromium. It tests restart, live changes, ZIP, expiry limits and verified resume. Two Chromium instances also transfer 64 MiB through a separate relay process with a five-second outage and a severed stream. The default Playwright suite covers desktop and mobile browser profiles. Mobile profiles are emulations.
- `make tools` installs pinned scanners under `.maintenance/tools/`. Gitleaks scans the working source snapshot, static assets and compiled WASM strings. npm audit includes development dependencies. [govulncheck](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck) checks Linux CLI source, production-tagged JS/WASM source and each cross-built native binary.
- The pinned scanner cannot read a WASM container directly. TailShare verifies the published gzip payload against the compiled WASM, checks the compiler, entry point and build tags, then passes the embedded module versions to the scanner's binary extract protocol at **module** granularity. This conservative gate can flag code the browser never calls. The separate tagged source report provides reachability information. Unknown build metadata, scan errors and findings fail the gate.
- Native CycloneDX 1.6 reports are checked against Go binary metadata and SHA-256. The WASM inventory uses the same production tags as compilation and must match the embedded module list, Go runtime and binary digest. npm generates a separate CycloneDX 1.5 inventory of production packages from the lockfile. Keep reports outside `public/` and `dist/`.
- `make release` runs verification, rechecks the site and scanned file hashes, and checks archived binaries against the inventoried executables. It stages six native archives, `tailshare-web.tar.gz`, eight inventories and `SHA256SUMS` under `.maintenance/releases/tailshare-…/`. Run `sha256sum --check --strict SHA256SUMS` inside that directory. Checksums detect changes. Distribute them through an authenticated channel.

The local suite cross-compiles macOS and Windows. Native execution and service checks on those platforms remain in the [native workflow](.github/workflows/cli.yml). The existing tag publication and [Pages deployment](.github/workflows/pages.yml) workflows are independent of these local commands.

## Performance baseline

[The reference](benchmarks/baseline.json) records samples from revision `814938e` on Linux. Each Go benchmark runs five times by default with `GOMAXPROCS=8`, a 500 ms target and serial packages. The workloads cover first and repeated searches across 10,000 names, 1,000 and 9,800 file catalogs, a 16 MiB stream, a half-complete resume and a 1 GiB stream. Allocated bytes per operation measure cumulative allocation. The browser measurement separately times three 32 MiB downloads from the native sender over loopback and verifies every saved byte. See the [benchmark notes](TESTING.md#local-measurements).

A median increase over 20% in time or 15% in allocated bytes, or a drop over 15% in browser throughput, fails the comparison. Missing, invalid or inconsistent samples, incompatible workloads and CPU or platform mismatches also fail. These are local regression thresholds, not internet performance targets.

For another machine, measure the trusted reference on that machine with the same harness, then keep that result separate while testing the candidate. Use an absolute path if switching checkouts.

```sh
make benchmark REPORT_DIR=.maintenance/reference-run SAMPLES=7
make regression BASELINE=.maintenance/reference-run/benchmark/current.json SAMPLES=7
make release BASELINE=.maintenance/reference-run/benchmark/current.json SAMPLES=7
```

`BASELINE` also works with `make propose` and `make verify`. Review raw logs under `benchmark/` and repeat noisy measurements on an idle machine. Replace the committed baseline only after reviewing the reference revision and its raw data.
