# Verification record

## Dependency maintenance checks (2026-12-17)

The follow-up update moved TypeScript to 7.1.2, csstype to 3.2.4 and tinyexec to 1.5.1. Both Go modules now use CBOR v2.10.0, BART v0.29.1 and compress v1.20.5. The native CLI also uses terminfo v1.2.1. Node, Go and Tailcat stayed on the versions in the earlier refresh below.

- The Linux race tests passed for both modules. A separate race-instrumented run included the native sender and production browser over private DERP. All six native targets passed vet and test compilation. Native macOS and Windows execution still requires CI.
- All 34 applicable public-relay checks passed across the five Playwright profiles using synthetic data and the pinned Tailcat CLI. These covered browser sharing, `tailcat serve`, `tailcat recv`, cancellation, revocation, live expiry changes and resumption.
- All five profiles passed the three-direction transfer benchmark and the local throughput control. The emulated Pixel 7 also passed the public-relay checks for repeated downloads, ZIPs, two concurrent recipients and a sustained 16 MiB download.
- On private loopback, the emulated Android receiver finished a 1,000,000,000-byte transfer after a 30-second outage at 80%. The sender verified the saved prefix and resumed at byte 804,257,792. Independent SHA-256 readback matched every block. Separate fixtures passed for a healthy stream, sender interruption, two silent stalls and a slow link.
- `npm audit signatures` verified registry signatures for all 55 installed packages and attestations for 30. The npm audit, Go source and binary scans, WASM module scan and secret scans passed. The retracted lz4 version in the Go module graph was absent from all eight inventories.

Run [the maintenance checks](DEPENDENCIES.md) separately from the optional relay measurements. Concurrent Vite previews can conflict, and concurrent transfers can distort the performance comparison.

## Dependency refresh (2026-12-17)

Local checks used Node.js 26.15.1, npm 11.21.3, Go 1.27.5 and Tailcat v0.8.0. The development server initialized the WASM engine in Chromium. A clean npm install, type check, 184 unit tests, the production build and bundle verification passed. The default Playwright run passed 61 tests across five profiles and skipped 59 conditional cases. Public relay tests were left off.

- On a private loopback relay, the native sender and the browser passed with both sides updated. The same test passed with the sender from `cli/v0.2.0` and the updated website, and with the updated sender and the website built from that tag.
- A 64 MiB browser transfer to the emulated Pixel 7 survived a five-second relay outage at 16 MiB. After a separate stream interruption at 48 MiB it resumed at that offset, retained one visit and passed independent SHA-256 readback. Reproduce this with the command below after building the site and installing Playwright's Chromium.
- Both Go modules passed race tests on Linux. All six CLI targets passed cross-platform vet, packaging and checksum checks. Native macOS and Windows execution and the updated GitHub Actions still require CI.
- `npm audit` and `govulncheck` for the Linux CLI and production WASM reported no known vulnerabilities. Gitleaks found no leaks in tracked source, the bundle or extracted WASM strings. Both workflows passed actionlint.

```sh
TAILSHARE_LARGE=receiver TAILSHARE_LARGE_BYTES=67108864 TAILSHARE_OUTAGE_SECONDS=5 \
  npm run test:e2e -- tests/e2e/large-file.spec.ts --project=mobile-chrome
```

## Sender review and performance (2026-12-16)

The review reproduced and fixed three failures. `tailshare transfers` requested an unsupported daemon action. Closing an SSH window could leave its TUI polling on a shared connection. A resize before the shell request could block the session. The service command now rejects unknown actions before calling a platform handler. The sender checks visit eligibility before walking a directory and again when admitting a recipient.

The Linux race suite passed five shuffled runs. A separate 25-run stress test covered resize bursts, rejected visits during a failed catalog refresh, and a stalled reader with three other active recipients. All three finished with the expected bytes. Pausing interrupted only the blocked transfer. The private-relay browser test also passed with the Go race detector enabled.

A coverage run exposed a timing assumption in the file-change test. Overwriting with truncation can cause an early EOF before the final verification. Separate same-size overwrite and truncation tests both passed 50 runs under the race detector. Other cases cover the recipient limit, ticket replacement, malformed and short frames, empty files, chunk boundaries, resume at EOF, checksums, the 20-entry history, sorted file IDs, path depth, private directory protection and Unicode normalization.

The local Go suite covered 61.7% of CLI statements and 81.9% of the share package on Linux, excluding the opt-in browser test. Module verification and `govulncheck` passed. The receiver's 184 unit tests, TypeScript check, Go transport tests and static bundle verification passed as well.

### Local measurements

These are medians of five Go benchmark runs on Linux AMD64 with a Ryzen 9 7950X, Go 1.27.5, `GOMAXPROCS=8` and a 500 ms target per sample. The baseline used the local cross-platform sender before this review. Allocations are cumulative bytes per operation, in decimal units. They do not measure peak memory use. [Run the benchmarks](cli/README.md#performance-checks).

| Work per operation | Time before | Time after | Allocated before | Allocated after |
| --- | ---: | ---: | ---: | ---: |
| Filter and clear 10,000 names, repeated | 419 µs | 61 µs | 275 kB | 115 B |
| Scan and encode 1,000 files | 6.56 ms | 5.62 ms | 2.20 MB | 1.49 MB |
| Scan and encode 9,800 files | 68.4 ms | 57.5 ms | 25.6 MB | 20.1 MB |
| Send 16 MiB | 9.21 ms | 7.92 ms | 19.0 MB | 112 kB |
| Resume 16 MiB at 8 MiB | 8.48 ms | 7.60 ms | 9.53 MB | 97 kB |
| Send 1 GiB | 728 ms | 686 ms | 1.21 GB | 2.25 MB |

The first search after a directory load builds a normalized name cache. That search took 620 µs and allocated 439 kB for the 10,000-name fixture. Repeated searches reuse the cache. The directory test uses a warm filesystem, zero-byte files and three protected directories. The sender test reads sparse files, computes SHA-256, frames the data and records progress over a synchronous in-memory pipe. Resuming verifies the prefix before sending the remaining bytes. Reusing a frame per transfer removed most of the allocation cost.

### Browser downloads

Two comparisons ran in opposite order, with three 32 MiB downloads per version per comparison. Each used a native Linux sender, the production WASM receiver in Chromium's Pixel 7 profile and a private loopback TLS DERP relay. Timing ran from the download click through browser save completion. The test compared every saved byte against the random source outside the timing interval.

With the previous frame writer the median was **7.33 MiB/s** (7.01–7.50). With the reusable frame it was **7.26 MiB/s** (6.34–7.53). The samples overlap and show no clear end-to-end speed improvement. This setup cannot measure performance on an Android handset, a public relay or a lossy connection.

## Native senders and optional SSH management (2026-12-16)

Use the [sender guide](cli/README.md#test-and-build) to reproduce the Linux checks. The native workflow runs on both AMD64 and ARM64 for each OS. Release publication waits for every matrix job.

| Check | Local result |
| --- | --- |
| Portability | The executables and test packages cross-compiled for all six targets. Go vet passed for each. |
| Linux | Race tests and the private relay browser test passed. OpenSSH connected to the packaged binary with a disposable key and a verified host fingerprint. The online daemon, picker, filter, PTY resizing and detachment worked. The daemon still answered after logout from the SSH manager. |
| SSH boundaries | Tests exercise persistent host identity, key-file permissions, invalid allowlists, username and key rejection, password rejection, PTY requirements, command, SFTP and forwarding rejection, and terminal detachment. |
| Windows emulation | Wine 11 ran the AMD64 command, TUI, drive, path, Unicode and catalog tests, including hidden files, hard links and parent junction substitution. Wine supplied broader ACLs than requested. The private state check rejected them. Native NTFS and Task Scheduler behavior need a Windows runner. |
| Native-only checks | macOS and Windows runtime checks were added to CI and were not run on native hardware locally. CI checks LaunchAgent plist generation and Windows task registration and login policy. The Windows registration test requires `TAILSHARE_SERVICE_TEST=1` and removes its temporary task. |

Before a desktop release, use a test account on each OS. Install the user service, enable it with `--now`, create a share and detach. Download after closing the terminal and again after logging out and back in. Verify protected folder access on macOS and battery operation on Windows. Check that stopping, restarting, disabling and uninstalling leave source files intact. Confirm the login behavior from an actual desktop session. A cross-build or CI service registration test cannot establish that behavior.

## Linux sender and live browser shares (2026-12-15)

Local verification used Go 1.27.5, Node 24 and the repository's Playwright profiles. See the [Linux guide](cli/README.md) for reproduction steps.

| Check | Result |
| --- | --- |
| Linux daemon and terminal | Eleven offline tests passed under the race detector, including encrypted restart, key loss, visit accounting, connection replacement, active expiry, changing files, unsafe paths, local socket permissions, service commands and TUI navigation. Both Go modules passed race tests. The CLI passed `go vet`, module verification and tidy checks. |
| Browser interoperability | The opt-in `TestBrowser` passed twice under the race detector using the real Go sender, production WASM, a private loopback TLS DERP relay and Chromium with Pixel 7 emulation. It verified the invitation after a daemon restart, a forced outage and nonzero verified resume, live edits, additions and removals, a ZIP with nested paths, link confirmation and key-only browsing. |
| Installation and service | Local `go install` and installation of a versioned module via a temporary local Go proxy succeeded. The manager and daemon ran in separate terminals with isolated XDG paths. The generated unit passed `systemd-analyze --user verify`. Service actions were tested with a stand-in for systemctl. No login service was enabled. |
| Packaging and static hosting | Static Linux amd64 and arm64 builds and archive checksums passed. The amd64 executable ran locally. The Linux workflow passed actionlint. `npm run build` and `npm run check:dist` passed with only approved static assets. |
| Browser regressions | 184 unit tests and 61 ordinary Playwright checks passed. The 59 opt-in or profile-specific skips include public-relay and benchmark scenarios. No physical mobile device was used. |
| Dependency scan | `govulncheck` v1.9.0 reported no vulnerabilities for the Linux CLI or the browser transport with its production WASM build tags. |

## Earlier browser verification

Verified locally on 2026-11-12 using Node 24, Go 1.27.4, and Playwright 1.65.0.

The latest CLI pagination checks are recorded under **On-demand CLI directories (2026-11-13)** below. Earlier records retain their original scope and date.

| Check | Result |
| --- | --- |
| `npm run build` | Passed; Go/WASM plus strict TypeScript plus static Vite production output |
| `npm test` | 103 tests passed, including browser share security/lifetimes, publication boundaries, CLI routing/transfers, worker RPC, progress coalescing, wake-lock lifecycle, and streaming ZIP output; also passed from a clean source snapshot before generated transport metadata exists |
| `cd transport && go test -race ./...` | 14 native SSH/SFTP tests passed, including binary/empty files, symlink replacements, file changes/truncation, cancellation, packet/path limits, upload lengths, and exclusive writes |
| `TAILSHARE_NETWORK=1 npm run test:e2e` plus targeted reruns | 71 distinct checks passed across all five browser profiles, including actual tailcat serve and tailcat recv transfers and 25 optimization checks. Four duplicate screenshot cases and five opt-in benchmark cases intentionally skipped in the ordinary suite |
| Desktop/mobile screenshot inspection | 1440px/390px application; 1280px/390px download prompt, expiry controls, CLI entry/connected/recovery, CLI upload, and transport loading/error/active wake-lock captures verified; real transfers passed in every browser profile |
| Impeccable finish review | Earlier accessibility/copy findings resolved. Link-confirmation, expiry, CLI receive/upload, and optimization reviews returned disposition ship. The optimization review checked eight desktop/mobile captures and sampled source; the documenter updated the surface story while preserving the design system. Generic fresh subagents used the fallback reviewer/documenter contracts |
| `npm audit` | Zero reported vulnerabilities, including development dependencies |
| Go `govulncheck`, js/wasm with shipping build tags | Zero reachable vulnerabilities; three advisories exist in required dependency modules whose affected packages are not imported/called by this application |
| `npm run check:dist` | Passed: approved asset paths only, relative entrypoint URLs, production CSP, licenses, valid compressed WASM, no symlinks, and Cloudflare per-asset size limits |
| `actionlint` v1.7.7 | GitHub Pages workflow passed syntax, expression, and permission-context checks locally |
| Gitleaks v8.30.1 | No findings in the prospective source snapshot, production text assets, or readable strings extracted from decompressed WASM |

The deployment workflow and Cloudflare commands are prepared, but no remote GitHub Actions run or hosted deployment has been performed from this workspace. Provider account/repository setup and a post-deployment check remain deployment steps.

## Publication review

The review covered the 50 files eligible for a first commit, configuration and dependency lockfiles, public assets, and the 70-file production bundle. Manual review and pattern checks found no private credentials, personal email addresses in source, developer home paths, developer name, or literal share credentials in the publishable files. Checks included the raw decompressed WASM bytes; a separate Gitleaks pass scanned its readable strings because binary files are normally skipped by that tool. Required public third-party license credits remain intact.

The review added ignore rules for local secrets and tool state, CI secret/privacy scans, and an explicit deployment asset allowlist. Eight publication tests verify the expected bundle and reject environment files, private-key files, personal-image directories, source maps, Git metadata, symlinks, and mismatched transport/runtime versions. Additional local probes confirmed eleven representative sensitive/artifact paths are ignored and five synthetic scanner fixtures are detected, covering an invitation, a token, and Linux/macOS/Windows home paths. Scanner fixtures and reports were kept outside the project.

The initial publication review used an isolated temporary repository. At the user’s later request, the project was initialized on `main` and saved in WIP commit `9db6b5b` before optimization work, using the neutral local identity `TailShare contributors <tailshare@localhost>`. No push or deployment has been performed. Choose your intended public identity before subsequent commits if you want GitHub attribution. The review does not cover future edits, older Git history, or an independently certified security audit.

## CLI interoperability extension

`npm run build:test-cli` installs the exact Tailcat version from `transport/go.mod` into ignored `transport/.build/`. The CLI browser test starts the actual executable with an ephemeral key, a temporary SSH configuration directory, and a synthetic read-only directory. In each of the five browser profiles it pastes the CLI key into the existing receive field, verifies browse-first behavior with no automatic download, browses nested/empty folders, downloads a file, verifies ZIP contents including binary and empty files, confirms symbolic links are skipped, checks the key stays out of HTTP request URLs, and disconnects. The process is stopped in cleanup. Regular CI keeps relay tests opt-in; a manual relay run builds the pinned CLI automatically.

Native Go tests use a loopback SSH/SFTP server to exercise the production adapter without public relays. TypeScript tests verify catalog validation, key routing without authentication downgrade, unknown-file rejection, complete and truncated transfers, cancellation, changed-file rejection before commit, and compatibility with the existing ZIP writer. CLI receiving relies on authenticated SFTP plus size/mtime checks, not a sender-provided file digest.

### Large-directory listing regression (2026-11-13)

This was an intermediate fix. The on-demand directory implementation below supersedes the whole-tree scan and its total-entry limit.

The command `tailcat serve --key=new --files=.` was tested with an installed v0.7.0 CLI and synthetic directories. A small share connected and downloaded successfully before the fix. With 200 subfolders containing one file each, the serial directory scan failed after 60.49 seconds. Reading up to eight folders concurrently connected the same fixture in 9.85 seconds and verified a downloaded file's bytes. These are individual public-relay observations, not throughput guarantees. The existing entry, metadata, path, and connection-time limits remain in effect.

The real CLI browser regression now serves a relative directory with `--files=.:ro`, without a trailing `files` argument, and includes 200 nested folders plus a file in the last folder. All five browser profiles passed browsing, file/ZIP content checks, and disconnect. The ten existing CLI-upload and upload-cancellation checks also passed, for 15 checks in this targeted run. This does not certify physical mobile devices or unlimited project/home directories.

All 106 TypeScript tests passed, including an unanswered listing, cancellation without a worker response, ignored late metadata, and synchronous bridge failures. All 16 native Go tests passed with the race detector. The new controllable SFTP peer verifies directory requests are pipelined, entries and IDs survive the merge, and cancellation/deadlines interrupt both an unresponsive directory listing and ancestor-stat operation. Production build and asset checks were repeated after the fix. Earlier full-suite and security-scan results above retain their original scope and date.

The publication scan was repeated for 57 commit-eligible files after CLI receiving, 62 after CLI uploading, and 71 after optimization, along with production assets and extracted WASM strings. New synthetic probes verify detection of bare CLI addresses and persisted private node keys. No personal developer identifiers or credentials were found; all probe data remains outside the project. Required public dependency copyright credits remain. The new SSH/SFTP imports were included in the js/wasm vulnerability scan: zero reachable vulnerabilities, with the same three advisories confined to unused dependency-module code.

### On-demand CLI directories (2026-11-13)

CLI receiving now opens only the root's first page on connection and lists other folders when opened. A directory page processes at most 128 names; the pinned Tailcat CLI normally returns 100 names per response. There is no total CLI catalog-entry cap. Recent pages are cached, older pages are reread when needed, and Refresh folder starts a new listing. Filtering and selection apply to the visible page. Folder downloads walk unopened descendants incrementally. Browser-origin selections and CLI upload manifests still have their existing 10,000-entry cap; ZIP, path, packet, timeout, and browser-memory limits remain separate bounds.

All 117 TypeScript tests and 18 native Go tests passed, with the Go race detector enabled. New tests traverse all 10,050 file entries through the paged client, build and inspect a 10,050-file ZIP without a whole-tree manifest, verify bounded cache rereads and cursor cleanup, and recover from a removed or unreadable folder. Native tests exercise a real loopback SSH/SFTP service with more than 10,000 children, session-bound entry capabilities, cursor replay rejection, symlink replacement, malformed directory responses, and cancellation of an unresponsive peer. ZIP duplicate paths spanning pages abort the archive; separate-file destination tests verify save-prompt timing, cancellation before traversal, and refusal to overwrite a previous output file.

The full production network suite passed **71 checks across all five browser profiles**, with nine intentional skips (four duplicate screenshot checks and five opt-in benchmarks). Each CLI receive check connects to a synthetic share containing a folder with 10,050 subfolders, opens it, changes pages, filters, revisits a page, and refreshes. It then removes that synthetic large folder before verifying the smaller recursive ZIP fixture, including a file in an unopened nested folder. The native and unit tests enumerate every entry; the browser test samples pages rather than clicking through all 10,050 folders. Browser-to-browser and browser-to-CLI transfers, expiry, cancellation, static subpath hosting, and worker/wake-lock behavior also passed. These results cover browser emulation, not physical phones.

A separate Chromium check against the installed Tailcat v0.7.0 used the exact `tailcat serve --key=new --files=.` command and verified downloaded bytes. A small synthetic directory connected in 1.82 seconds; a directory with 200 subfolders containing one file each showed its initial page in 3.33 seconds. The earlier 9.85-second result above waited for the entire 200-folder catalog; this implementation deliberately defers that work. These are individual public-relay observations, not controlled throughput measurements or guaranteed timings.

The production WASM/TypeScript build and distribution allowlist checks passed. Publication scans found no secrets or personal paths in the 76 eligible source files, static production assets, or readable strings extracted from decompressed WASM. No dependencies were added for pagination. Desktop and mobile captures are recorded as `.impeccable/review/cli-paged-chromium.png` and `.impeccable/review/cli-paged-mobile-safari.png`; the pagination preserves the incumbent console design.

A fresh finish reviewer identified retained list scrolling between pages. Successful page/folder/refresh navigation now resets the file list to its first row. The rebuilt production app passed all five CLI browser checks again, including assertions after scrolling to the bottom and choosing Next, Previous, and Refresh. The reviewer scored that fix resolved with disposition `ship`; this verdict covers the named fix. A fresh generic agent used the skill's fallback reviewer contract, and the following documenter pass preserves the existing design system.

## What the tests exercise

The browser-to-CLI extension adds real `tailcat recv` inbox tests for separate files, streaming ZIP, and `--accept-dirs` folder trees. They verify content and paths on disk, preservation of a pre-existing inbox file, unique flat names, no sending just from pasting a key, clearing the key after starting, rejection of tree mode on a flat inbox, and absence of keys in HTTP URLs. A controlled pause after an actual SFTP write exercises cancellation and checks that only one 256 KiB partial batch remains, with accurate recovery guidance. All fixtures are synthetic. Native tests additionally exercise exclusive creation against existing files and symlinks, invalid plans/paths, unknown IDs, length/chunk limits, and writes after cancellation. TypeScript tests verify preflight selection checks, bounded streaming, ZIP contents, failed final acknowledgements, and cancellation during WASM loading or a write.

The unit suite covers selected-file boundaries, nested folder enumeration, unsafe/traversal/device paths, duplicate names, integer bounds, manifest and frame limits, fragment credentials, token generation, fragmented binary transfers, empty files, incorrect authentication, unselected file requests, revocation, expiry, oversized or altered content, SHA-256 verification, ZIP paths/contents, memory limits, cancellation cleanup, and native writable-stream adapters.

Each browser-to-browser network test starts a sender and a recipient in independent browser contexts and uses the compiled WASM against public DERP relays. Only generated synthetic files are shared. Tests exercise usage-limited shares over real WASM: the final admitted recipient can download repeatedly, new key connections are refused, and an explicit disconnect closes an exhausted share. Never-expiring shares are also exercised. Tests check link-triggered file-list confirmation, keyboard focus containment and dismissal, key-only browsing without downloads, confirmed ZIP/separate/single-file downloads, and pasted-link behavior. They also browse nested directories; verify text, binary and empty files; inspect downloaded ZIP bytes; check removal of the fragment and absence of its key in HTTP URLs; stop sharing; and verify a subsequent download fails. UI tests exercise selection, search, removal, invalid invitations, and horizontal overflow checks.

A separate offline browser check serves the exact production bytes under a GitHub-style project subpath, initializes the real WASM while blocking relay-map requests, and checks that assets stay under the subpath. This runs in regular CI without public relay dependencies.

Profiles: desktop Chromium, Firefox, WebKit, Pixel 7 / Chrome emulation, and iPhone 13 / Safari emulation. Native picker adapters are tested with fake writable handles; real network browser tests deliberately exercise the Blob-download fallback to avoid unattended native save dialogs.

## Optimization verification and measurements

The optimization checks cover worker preparation without relay traffic, a failed runtime download and retry, a host that already decompresses the WASM response, worker termination/recovery, matching runtime/WASM versions, stable action positioning when the engine becomes ready, and optional wake-lock feedback/release. The failure-injection harness was corrected to schedule termination after its debugger call returns. A later WebKit trace identified a lost click when removing the loading message changed the page's scroll limit; the status now remains in place and a regression test checks the action's position at that scroll limit. The final 25 optimization checks passed in all five browser profiles. Wake-lock tests use synthetic handles, including pending acquisition, visibility changes, denial, and system release. They do not establish physical-device behavior. Native tests verify varied binary content across multiple pipelined SFTP batches. Existing fragmented-transfer tests exercise the coalesced browser frames without changing their wire format.

The opt-in `performance.spec.ts` benchmark verifies output bytes while measuring a 4 MiB file and sixteen 16 KiB files through public DERP relays. The baseline used the WIP production build; the final run used worker transport, bounded SFTP pipelining, coalesced browser frame writes, and throttled progress. Both endpoints ran on the same development machine in Chromium. These are single-run elapsed observations, not controlled throughput guarantees or statistically established improvements.

| Operation | Before (seconds) | Final run (seconds) |
| --- | ---: | ---: |
| Browser share startup after selecting files | 0.382 | 0.862 |
| Browser → browser, 4 MiB | 4.239 | 3.861 |
| CLI → browser, 4 MiB | 10.533 | 8.245 |
| Browser → CLI, 4 MiB | 10.440 | 7.393 |
| Browser → browser, sixteen files as ZIP | 5.826 | 4.881 |
| CLI → browser, sixteen files as ZIP | 9.312 | 9.342 |
| Browser → CLI, sixteen separate files | 4.890 | 4.886 |

The receiving ZIP measurements include selecting the sixteen checkboxes; CLI upload measurements include connection setup. Startup depends on how much prewarming completed and on relay setup. Many-small-file results are therefore not directly comparable across transfer directions. An intermediate run ranged from 3.866 seconds for CLI upload to 7.414 seconds for browser-to-browser transfer; this prompted coalescing each browser frame's header and payload into one worker write. Public-relay variation prevents attributing the final timing change solely to that adjustment. No run showed main-thread tasks over 50 ms; the final run's largest frame gap was about 16.8 ms. This desktop workload does not demonstrate a measurable UI improvement from moving transport work off-thread, nor does it predict phone performance.

## Limits of this verification

Mobile emulation does not certify physical phones, OS file pickers, screen-lock behavior, background execution, or device memory limits. The tests use small synthetic files rather than multi-gigabyte transfers. They do not constitute an independent security audit or guarantee relay availability. Both endpoints ran on one development machine through real relays; separate physical networks were not tested. The transfer protocol and static build are ready for device-level acceptance testing.

The UI screenshots are in `.impeccable/review/`; Playwright reports and traces are ignored build artifacts. Test traces can contain ephemeral synthetic-test invitations and should not be generated using personal files.

## Browser reconnect and resume (2026-12-14)

The local resilience change passed 154 TypeScript tests. Fault injection covers torn data/end frames, empty files, a stalled sender stream, reconnects between separate files, and a six-hour outage under a simulated clock while preserving streaming ZIP output. Output bytes and archive entries are compared with the originals. Tests also cover cancellation during backoff and a late dial, expiry during an outage, unchanged use counts, changed source prefixes/manifests, unreadable sources, checksum failures, save errors, revoked or invalid reconnect tickets, and the 64-visit retention bound. These checks use synthetic files and do not wait six real hours.

The full offline production-browser run passed 56 checks across Chromium, Firefox, WebKit, Android Chrome emulation, and iPhone Safari emulation, with 39 intentional skips for opt-in network/benchmark work and duplicate screenshots. The new receiver checks retain a 64 KiB prefix, show the waiting and checking states, resume a separate-file batch without duplicate downloads, and cancel without saving a partial file. They initialize the real WASM worker, then substitute a framed I/O peer without public-relay requests. Desktop/mobile screenshots were inspected in `.impeccable/review/recovery-waiting-*.png`; a final targeted run verifies the refined paused-connection copy.

The new opt-in relay test uses a real Tailcat/WASM sender and receiver, deliberately severs the receiver's stream midway through a synthetic 1 MiB file, then verifies that file and the next file byte-for-byte after reconnecting. It passed with a desktop Chrome sender and both desktop Chrome and Android Chrome-emulated receivers. A one-use share stays at one use and the sender shows the resumed attempt under the original recipient number. The first run completed both transfers but failed an ambiguous final UI locator; that locator was narrowed to upload rows and the rerun passed.

Run the recovery checks with:

```sh
npm test
npm run build:web
npm run check:dist
npm run test:e2e -- tests/e2e/resume.spec.ts
TAILSHARE_NETWORK=1 npm run test:e2e -- tests/e2e/resume.spec.ts --project=chromium --project=mobile-chrome --grep 'real Tailcat'
```

The three existing Chromium public-relay checks also passed: invitation confirmation/key browsing and revocation, separate/single-file downloads, and use-limit enforcement with graceful disconnect. Together with the two new reconnect checks, five real-relay checks passed.

The production build, distribution allowlist, and redacted source/bundle secret scans passed. No dependencies or Go/WASM bridge changes were added. This verifies a stream interruption over real relays plus deterministic long-outage simulation, not a physical Android phone changing Wi-Fi/mobile networks, six hours of real network loss, tab discard, or a disk writer surviving device sleep. Those remain device-level acceptance checks. Automatic resume applies to browser-to-browser transfers only; CLI retry behavior is unchanged.

## Live expiry extension (2026-12-14)

The local extension passed 174 TypeScript tests. Twenty new cases cover idle recipients, extending during a blocked destination write beyond the original deadline, switching to Never, learning a missed extension on reconnect, unchanged use limits and credentials, refusal after stop/expiry, invalid durations and the 24-hour horizon, legacy framing, serialized large frames, coalesced updates behind a stalled write, extension during manifest delivery, invalid/shortened policy messages, and refusal to commit after an unconfirmed deadline. Existing expiry tests also verify that sender revocation is immediate while the receiver's bounded refresh window cannot authorize a completed save.

The full offline production-browser suite passed 61 checks across Chromium, Firefox, WebKit, Android Chrome emulation, and iPhone Safari emulation, with 49 intentional opt-in/duplicate skips. The new sender UI test verifies the action remains enabled during an upload, keyboard activation and visible focus, additive date/time changes, unchanged link, recipient updates, Never, Stop, and no horizontal overflow. Initial test-only assertions were corrected to enter keyboard modality before checking `:focus-visible` and to use the single-file completion wording.

Four targeted real Tailcat/WASM relay checks passed with a desktop Chrome sender and desktop/Android Chrome-emulated receivers: two live-extension checks and two existing interrupted-stream recovery checks. The new test pauses an actual sender write, extends the deadline while uploading, verifies the receiver's date/time and unchanged invitation, compares the downloaded 1 MiB synthetic file byte-for-byte, then changes the idle share to Never and checks the receiver updates without a new file request. The recovery tests still verify resumption under a one-use limit. Mobile emulation is not a physical-device or background/screen-lock certification.

Strict TypeScript, the production web build, static distribution validation, and redacted Gitleaks source/production-text scans passed. No dependencies or Go/WASM bridge code changed. README and security documentation describe the unchanged link/key, additive extension, 24-hour horizon, legacy-peer behavior, and 45-second receiver refresh window.

Desktop (1440 CSS pixels) and mobile (390 CSS pixels) captures in `.impeccable/review/expiry-*.png` were inspected. A fresh generalist reviewer using Impeccable's fallback contract returned disposition `ship`, with no material fixes. A separate fresh fallback documenter confirmed this ordinary extension preserves PRODUCT.md, DESIGN.md, and `.impeccable/design.json`. The detector's 78 existing font/color advisories were reported without changing the incumbent system. Review artifacts and ephemeral test credentials remain ignored. The work was developed on a local feature branch; nothing was pushed or deployed for this change.

To repeat the extension checks:

```sh
npm test
npm run build:web
npm run check:dist
npm run test:e2e
TAILSHARE_NETWORK=1 npm run test:e2e -- tests/e2e/expiry-extension.spec.ts --project=chromium --project=mobile-chrome
```

The extension subsequently shipped in `a36d120`. The GitHub Pages build and deployment succeeded, and the live bundle contained the new controls and protocol support.

## Transfer throughput (2026-12-14)

All measurements used synthetic files. The live tests loaded the deployed site and transferred through real Tailcat/WASM connections. Both browsers ran on one Linux machine with the same uplink. The receiver used Playwright's Pixel 7 profile and the in-memory browser download path. This setup cannot reproduce a phone's radio, power management, background suspension or filesystem.

Times run from clicking download through browser download completion on an established connection. The test then checks all file names in a batch and compares every output byte with the source. The ZIPs use stored entries so compression cannot explain any timing difference. Packaging time for a sender-created ZIP is outside the measurement. A ZIP requested in TailShare still retrieves each file separately before the receiver saves the archive.

### Linux desktop sender to Android Chrome emulation

The test explicitly selects desktop input and the host browser's user agent for the sender, then checks both at runtime. Each live session reused the connection for three solo transfers, the batch tests and the first of two concurrent recipients. All downloads below matched their source bytes. No reconnect was observed.

| Workload | Session 1 (s) | Session 2 (s) |
| --- | ---: | ---: |
| 4 MiB, three consecutive downloads | 2.34, 4.66, 5.58 | 3.66, 1.70, 5.04 |
| Sixteen 16 KiB files, zipped before sharing | 1.24 | 1.26 |
| Same files, downloaded separately | 2.20 | 4.06 |
| Same files, ZIP created on receiver | 2.36 | 2.63 |
| Two simultaneous receivers, 4 MiB each | 5.07 and 9.21 | 7.60 and 14.26 |

The six solo transfers had a median of 4.16 s and ranged from 0.72 to 2.35 MiB/s. The largest variation within one connection was roughly threefold. Two recipients completed successfully together in both sessions, with the slower recipient taking nearly twice as long as the faster one. For many small files, creating one ZIP before sharing avoided repeated requests and was fastest in both sessions.

A third live session downloaded and verified one 16 MiB file in 15.92 s (1.01 MiB/s). The receiver passed 8 MiB at about 6.5 s and 16 MiB at 15.85 s. The longest observed gap between reads was 245 ms. No reconnect was needed.

### Additional observations

An initial set of live runs inherited the Android profile on **both** peers. Of eight solo 4 MiB attempts, seven completed in 2.13–12.22 s. One showed 2.8 MB of 4 MB when the original test stopped at 120 s **total elapsed time**. The build used for that trial waited for 120 s **without progress** during the data phase before attempting recovery. This observation cannot establish whether recovery would have succeeded. The test now allows 240 s per download and samples progress at both ends every 10 s. A follow-up 16 MiB transfer in this initial configuration took 24.25 s without reconnecting.

With both tabs in one context and a local byte stream in place of the worker and network transport, three 4 MiB transfers took 0.132–0.139 s. This retains framing, hashing, rendering and the browser save path. It cannot distinguish delays in the worker, Go/WASM, relay or network. In an initial fast local batch, Playwright observed only six of sixteen separate downloads even though the receiver reported verification. The cause is unresolved. The control now uses ZIPs for batches and the live test checks all sixteen downloads individually.

Three more desktop runs used a local production build and public relays. Median elapsed seconds were as follows.

| Direction | One 4 MiB file | Sixteen 16 KiB files |
| --- | ---: | ---: |
| Browser to browser | 11.26 | 9.72 |
| CLI to browser | 14.96 | 12.26 |
| Browser to CLI | 9.89 | 14.99 |

Browser receivers saved the batch as a ZIP. CLI uploads included connection setup and sent files separately. No main-thread long tasks were recorded in the measured phases. In the browser-to-browser single-file runs, about 7.2–12.4 s elapsed waiting for reads from the worker. Those waits also include the remote sender and network. A read already underway when timing starts may be omitted. File selection and test-side byte comparisons are excluded from the new timings, so earlier benchmark numbers are not directly comparable.

### Repeat the measurements

Build the site with `npm run build` and the CLI with `npm run build:test-cli` for the desktop matrix. The commands use a local preview of the build. Only the first command bypasses Tailcat transport. The other commands consume public relay bandwidth and run only when opted in.

```sh
TAILSHARE_THROUGHPUT=local npm run test:e2e -- tests/e2e/throughput.spec.ts --project=mobile-chrome --trace=off --output=test-results/local-control
TAILSHARE_THROUGHPUT=1 npm run test:e2e -- tests/e2e/throughput.spec.ts --project=mobile-chrome --trace=off --repeat-each=2 --output=test-results/mobile-relay
TAILSHARE_THROUGHPUT=sustained npm run test:e2e -- tests/e2e/throughput.spec.ts --project=mobile-chrome --trace=off --output=test-results/sustained
TAILSHARE_BENCHMARK=1 npm run test:e2e -- tests/e2e/performance.spec.ts --project=chromium --trace=off --repeat-each=3 --output=test-results/matrix
```

The ignored Playwright output directories contain `throughput.json` or `measurements.json`. Read gaps and approximate MiB checkpoints include protocol framing. The sample is too small to estimate a service-wide failure rate.

## Large single-file transfers and interruptions (2026-12-14)

The opt-in `large-file.spec.ts` test uses a Linux desktop Chromium sender, a Chromium receiver emulating a Pixel 7 and the production site build. Each endpoint runs its own Tailcat/WASM worker. A test-only Go process serves the build and a real DERP relay over loopback TLS on two local ports. Each browser can reach its own port, so the test can interrupt either endpoint independently. No test traffic goes through public relays. No test server, alternate relay settings or instrumentation ship in the web bundle.

The receiver replaces the OS file picker with a handle in Chromium's origin-private file system in a disposable disk-backed profile. The app streams to a real writable file, checks its SHA-256 and closes it. Outside the timing window the test reads the committed file back and compares independent SHA-256 digests of every 4 MiB block against the random source. It checks that each resume offset equals the number of bytes already written and that a one-use share still counts one visit. The source, receiver profile and relay are temporary. Results in ignored `large-file.json` files contain only measurements.

The fault runs close the selected endpoint's relay WebSocket at 25% and refuse its relay connections for eight seconds by default. The TCP stream can survive this. At 75% the test separately severs the receiver's file stream to force an application-level resume. These two interruptions exercise different recovery paths.

### One 1 GB file

| Test | End-to-end time | Delay after relay interruption | Delay at 75% |
| --- | ---: | ---: | ---: |
| No interruption | 135.0 s | — | — |
| 8 s receiver outage, existing behavior | 241.6 s | 65.0 s, then 28.9 s | 10.4 s |
| 8 s receiver outage, experimental retry armed but never triggered | 158.3 s | 12.6 s | 10.2 s |
| 30 s receiver outage, experimental chunk retry triggered | 181.8 s | 34.4 s | 11.2 s |

The uninterrupted run averaged 7.41 MB/s. Each successive 100 MB took about 13–14 s throughout the file. The two runs with eight-second outages used the same fault schedule. After a few MB of queued data drained, one transfer delivered just one complete 64 KiB chunk between two long gaps. The second transfer recovered on its own in under 13 s. Neither used an application-level retry at 25%, so **the difference between these two times cannot be credited to the experiment**.

The longer outage exercised the experimental retry on the full-size file. The receiver asked to resume at 254,214,144 bytes, which the sender rechecked in 3.1 s. The receiver resumed writing after 34.4 s. This trial used a different outage duration, so it demonstrates recovery without establishing a speedup.

In all three interrupted runs the forced break at 75% led to another request for the remaining bytes. The sender rechecked 750,059,520 bytes in 9.1–9.3 s. All four files passed verification. The results show how a brief relay interruption can stall a live connection for much longer than the outage, and how a later reconnect incurs a separate local verification cost.

### Smaller comparison runs

| 32 MiB file | Longest gap between writes | Total time |
| --- | ---: | ---: |
| Receiver outage, existing behavior | 94.8 s | 111.5 s |
| Sender outage, existing behavior | 98.4 s | 113.0 s |
| Receiver outage, retry after 30 s on one pending worker read | 90.2 s | 109.9 s |
| Receiver outage, retry after 30 s without a complete chunk | 31.2 s | 39.1 s |
| Sender outage, retry after 30 s without a complete chunk | 31.2 s | 39.1 s |

The worker sometimes delivered a few kilobytes while the receiver was waiting for a complete 64 KiB chunk. The single-read timer never fired in that test. In the two chunk-based trials a fresh stream resumed from exactly 8 MiB and again at 24 MiB after the forced stream break. Both completed files verified. The baseline build allowed 120 s between complete chunks. The test harness applied the 30 s alternatives only to the first stream.

These historical measurements used the test harness available at `25b6f9c`. For the current build, see [Integrated adaptive recovery](#integrated-adaptive-recovery) below.

## Adaptive recovery experiment (2026-12-14)

This follow-up isolates a **single** relay interruption. The earlier 75% forced break is disabled. The primary measurement is the time from closing the relay connection until the next 8 MiB has reached the file writer, including the outage itself. About 4 MB of buffered data sometimes arrived after the connection closed. A single new write could therefore give a misleadingly short recovery time.

Each run started with a new share, two fresh Chromium profiles and a private loopback relay. Some runs overlapped on the same Linux host. The file contents were generated separately, and transport retries and buffering varied between runs. Equal outage schedules do not guarantee equal packet delivery. Compare the range and frequency of long waits as well as the median. The [individual measurements](docs/recovery-results.csv) include only verified outputs, with no invitations, file contents or device identifiers.

### Policies under test

- **Current** refers to the baseline at the time of the experiment, with a two-minute deadline between complete chunks.
- **Fixed** triggers a reconnect after 30 seconds without a complete 64 KiB chunk while awaiting data.
- **Adaptive** starts with that same 30-second deadline. It defers the retry if at least 10 KiB arrived in approximately the last 15 seconds and a fragment arrived within five seconds. The second variant lowers the threshold to 8 KiB, the amount needed every 15 seconds to deliver a 64 KiB chunk in 120 seconds. Fragment counts use one-second buckets.
- Each experimental rule acts only on the first stream. Normal application timeouts, retry delays, resume credentials, expiry and verification still apply. These measurements preceded integration into the receiver.

### Repeated 32 MiB trials

All 55 transfers in this follow-up passed file verification, independent disk readback, offset and share-use checks. The 32 outage trials below each interrupted one endpoint for eight seconds at 25%. Each row includes four sender outages and four receiver outages.

| Policy | Median to next 8 MiB | Longest | Over 60 s | Early retries |
| --- | ---: | ---: | ---: | ---: |
| Current | 94.4 s | 108.8 s | 5 of 8 | 0 |
| Fixed 30 s | 28.2 s | 32.8 s | 0 of 8 | 4 |
| Adaptive, 10 KiB | 22.7 s | 32.8 s | 0 of 8 | 3 |
| Adaptive, 8 KiB | 32.7 s | 33.1 s | 0 of 8 | 6 |

Neither adaptive guard deferred a retry in these outage trials. Both effectively used the fixed timer here. The spread across the three experimental medians reflects different stream behavior and is insufficient to rank the thresholds. The consistent finding was fewer long waits. Eight additional healthy transfers, two per policy, completed without a reconnect in 6.5–7.7 s.

### 1 GB receiver outages

The table gives seconds to write the next 8 MiB, then seconds to finish the entire download in parentheses. Each cell is one trial. The adaptive tests here used the 10 KiB threshold.

| Outage and progress | Current | Experimental | Early retry fired |
| --- | ---: | ---: | --- |
| 8 s at 25%, fixed timer | 14.5 (172.2) | 13.3 (167.0) | No |
| 8 s at 25%, adaptive | 21.7 (191.3) | 29.8 (198.8) | No |
| 30 s at 25%, adaptive | 51.7 (219.0) | 35.4 (196.4) | Yes |
| 30 s at 80%, adaptive | 134.7 (307.7) | 44.1 (219.2) | Yes |

Both short-outage pairs recovered without an application reconnect, so differences there reflect run-to-run variability. The largest gain came late in the download. Both policies reopened the stream at exactly 804,192,256 bytes. The sender took 11.4–12.0 s to recheck those bytes in both cases. The experimental timer saved about 90 s by starting recovery sooner.

### Slow delivery without a relay outage

Seven 16 MiB trials paced receiver reads in fragments of up to 1 KiB while the writer crossed two 64 KiB chunks starting at 25%. The test slowed the flow from the worker to the page. It did not throttle a physical network. The amount already buffered at the trigger varied, so the CSV records how many bytes were actually paced.

- At 1,536 bytes/s the fixed timer caused an unnecessary reconnect. Total time was 121.2 s, compared with 89.2 s for current behavior and 88.1–88.3 s for the adaptive variants. Both adaptive rules deferred the early retry.
- At 640 bytes/s the 10 KiB threshold interrupted a progressing chunk. The 8 KiB threshold deferred and let that chunk finish. Both the current and 8 KiB trials later had a normal reconnect after leaving the paced section. The 10 KiB run had substantially fewer bytes subject to pacing. These three runs are useful for observing retry decisions but unsuitable for comparing completion times.

The 8 KiB guard was the only experimental setting that avoided early retries at both rates. The original test-only policy comparisons, including the `TAILSHARE_EARLY_RETRY` and `TAILSHARE_MIN_PROGRESS_KIB` overrides, can be reproduced using the instructions and code at `25b6f9c`.

## Integrated adaptive recovery

The receiver now uses the 8 KiB guard on resumable browser downloads. The large-file test leaves reconnect decisions to the built app. It can interrupt a relay connection, pace reads from the worker, or hold a read for 60 seconds on each of two successive streams. The last case checks that the receiver dials again in 29–45 seconds each time, including its retry delay. The test also checks the saved offset, prefix verification, full file contents on disk and the one-use limit.

### Local results

The desktop Chromium sender and Pixel 7 Chromium profile used the loopback relay described above. All 11 transfers passed independent file verification. Three of these checks repeated the late receiver outage, two silent reads and slowest paced delivery after rebuilding the WASM binary. The time to save the next 8 MiB starts at the relay interruption and includes the outage and any prefix check.

| Test | Result |
| --- | --- |
| 1 GB, 30 s receiver outage at 80%, twice | Next 8 MiB in 42.3 and 43.0 s, including 9.9–10.6 s to recheck 804,192,256 bytes. Finished in 179.6 and 180.3 s. |
| 32 MiB, 30 s sender outage at 25% | Next 8 MiB in 35.5 s. Finished in 40.3 s. |
| 32 MiB, two silent reads at 25% and 75%, three times | The first redial began after 31 s and the second after 32 s in each run. All three finished in about 69 s. |
| 16 MiB, paced at 1,536 bytes/s, twice | No reconnect in either run. The longest gap between writes was 42.6 s. |
| 16 MiB, paced at 640 bytes/s, twice | The longest gaps between writes were 102.2 and 102.4 s. In both runs the receiver kept the connection through the paced section and reconnected later at 9 MiB. |
| 32 MiB, healthy connection | No reconnect. Finished in 6.2 s. |

The earlier baseline took 134.7 s to save the next 8 MiB after the same late 1 GB outage. That baseline is a single trial. Relay buffering and host load vary. These tests do not measure physical Android storage, radio handoffs, screen lock, OS suspension or congestion on public relays.

The unit tests use a simulated clock to check the 30-second trigger, fragment freshness and byte threshold, five-second rechecks, the two-minute ceiling and the limit of one early retry per saved offset. They also cover legacy senders, prefix rechecks, final verification, failed writes, share expiry and cancellation.

### Repeating the integrated tests

Install Playwright Chromium and the Go toolchain required by `transport/go.mod`, then run `npm run build`. Allow several GB of free disk space for the large fixture and its copy. Each run starts its own private relay and serves `dist/` on loopback.

```sh
TAILSHARE_LARGE=receiver TAILSHARE_SINGLE_FAULT=1 TAILSHARE_FAULT_PERCENT=80 \
  TAILSHARE_OUTAGE_SECONDS=30 node_modules/.bin/playwright test \
  --config=playwright.recovery.config.ts --output=test-results/late-outage

TAILSHARE_LARGE=stall TAILSHARE_LARGE_BYTES=33554432 \
  node_modules/.bin/playwright test --config=playwright.recovery.config.ts \
  --output=test-results/repeated-stalls

TAILSHARE_LARGE=slow TAILSHARE_LARGE_BYTES=16777216 TAILSHARE_SLOW_BPS=640 \
  node_modules/.bin/playwright test --config=playwright.recovery.config.ts \
  --output=test-results/slow-link

node scripts/recovery-results.mjs test-results/late-outage test-results/slow-link
```

The default file size is 1,000,000,000 bytes. Set `TAILSHARE_LARGE=sender` to interrupt the sending endpoint or `baseline` for a healthy connection. Relay outages default to eight seconds at 25%. Omit `TAILSHARE_SINGLE_FAULT` to add a forced stream break at 75% to a relay outage. Use separate output directories to retain earlier measurements. The CSV exporter accepts verified single-fault and baseline runs. It leaves experimental retry counters blank for integrated runs. For the two-stall test, compare the `stalls` and `dials` timestamps in `large-file.json`.
