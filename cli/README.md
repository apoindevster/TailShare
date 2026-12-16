# TailShare for Linux

Share live files and folders with anyone who has a browser. The Go daemon serves the original files from your Linux account over Tailcat. Close the terminal or the sender's browser and the daemon keeps serving. Your computer must stay awake, online, and able to read the selected paths.

This creates a new invitation. It cannot take over an existing browser session. The recipient opens the link in [TailShare](https://apoindevster.github.io/TailShare/) or pastes the key into **Receive files**. They need no installation. The daemon speaks TailShare's browser protocol. For an inbox or an SFTP client, use the separate upstream `tailcat recv` or `tailcat serve files` commands.

## Install

Use Linux 5.6 or later with the `openat2` system call available. The optional user service requires systemd. Install the latest release with Go 1.27.5 or a Go installation with automatic toolchain downloads.

```sh
go install -trimpath github.com/apoindevster/TailShare/cli/cmd/tailshare@latest
bin=$(go env GOBIN)
export PATH="${bin:-$(go env GOPATH)/bin}:$PATH"
tailshare --help
```

Go installs into `GOBIN` when set and otherwise the first `GOPATH` entry's `bin` directory. For a specific release, replace `@latest` with a version such as `@v0.1.0`. For the development version use `@main`, or run the following from the root of a local checkout.

```sh
(cd cli && go install -trimpath ./cmd/tailshare)
```

For a prebuilt binary, download `SHA256SUMS` and the matching archive from [GitHub Releases](https://github.com/apoindevster/TailShare/releases/latest). Choose `tailshare-linux-amd64.tar.gz` for x86-64 or `tailshare-linux-arm64.tar.gz` for ARM64. In the download directory run `sha256sum --check --ignore-missing SHA256SUMS` and confirm the archive is listed as OK. Extract it and install the `tailshare` executable into a stable directory on your PATH, for example `$HOME/.local/bin`. The archives include this guide and third-party licenses.

## Start and stop

From your regular Linux account, install the user unit and start the daemon now and at login.

```sh
tailshare service install
tailshare service enable --now
tailshare tui
```

`tailshare` with no arguments also opens the manager. Press **q** to detach. You can also open the **3 Daemon** tab to install the unit, start or stop it, and toggle login startup. Installation records the absolute executable path. Reinstall the unit if you move the binary. Use `tailshare service restart` after upgrading.

| Command | Effect |
| --- | --- |
| `tailshare service status` | Show installation, running state and autostart |
| `tailshare service stop` | Disconnect everyone and take links offline until next start |
| `tailshare service start` | Restore active shares under the original links |
| `tailshare service disable --now` | Stop now and disable login startup |
| `tailshare service uninstall` | Stop, disable and remove the generated unit, retaining private state |

User services normally follow your login session. If you need service after the last logout or before login, review your machine's policy and `loginctl show-user "$USER" -p Linger`. An administrator can allow `loginctl enable-linger "$USER"`. This affects **all** of your user services and does not unlock encrypted home directories or prevent sleep. TailShare never changes this setting.

Without systemd, run `tailshare daemon` in the foreground under your preferred supervisor and open `tailshare tui` in another terminal as the same user with matching XDG paths. Stop the foreground process with Ctrl+C. Run only one daemon per state directory.

## Custom browser URL

To use a custom Pages domain, save the HTTPS address where you host the TailShare receiver. Include any deployment subdirectory, such as `https://example.org/TailShare/`. Only use a site you trust. Its JavaScript can read the invitation key in the URL fragment.

```sh
tailshare config web-url https://share.example.org/
tailshare config web-url                 # Show the effective URL
tailshare config web-url --reset         # Remove the saved setting
```

For a temporary override, set `TAILSHARE_WEB_URL` when launching the CLI or TUI.

```sh
TAILSHARE_WEB_URL=https://share.example.org/ tailshare tui
TAILSHARE_WEB_URL=https://share.example.org/ tailshare links "$id"
```

The CLI and TUI check the environment first, then `$XDG_CONFIG_HOME/tailshare/web-url` (normally `~/.config/tailshare/web-url`), then the project's GitHub Pages URL. No service restart is needed. An invalid URL, including one containing credentials, a query or a fragment, is rejected before a share is created.

The setting applies to new links and to links retrieved for existing shares. Reopen the invitation with **l** or run `tailshare links "$id"` to copy the updated URL. The TUI shows the destination while masking the key. Changing the URL preserves the key, expiry and visit count. Previously sent links still point to the old site. Browser-created shares continue to use the address of the open page.

## Create a live share

1. Press **n**. Browse with arrow keys or **h/j/k/l**, toggle a file or folder with **Space**, or select the current directory with **.**. You can select from multiple directories.
2. Press **c** to review the full paths. **Anything added to a shared folder later can be downloaded.** Use a dedicated folder that only trusted users can modify. Press **Esc** to adjust the selection or **Enter** to continue.
3. Set a name, expiry, and visit limit. Press **Enter** to advance and submit the last field. The defaults are 24 hours and one recipient visit. Wait for **Ready** before distributing the invitation.
4. Use **l** from the share list to reopen the invitation. Press **c** to copy the link, **k** to copy the key, or **v** to reveal or hide them. Clipboard copy uses OSC 52 and depends on terminal settings. Keep both credentials private and send one through a trusted channel.
5. A link opens the download confirmation. A key opens the file browser. The recipient can download individual files, select several, or save a ZIP with the folder structure. **Refresh file list** picks up changes in an open visit without consuming another use. Refresh clears previous selections.

| Screen | Controls |
| --- | --- |
| **1 Shares** | **↑/↓** select, **Enter** rescan and inspect, **e** extend, **p** pause or resume, **r** revoke or clear an ended record |
| **2 Transfers** | Scroll through active uploads and the 20 most recent attempts. Sent means the final frame was sent. Only the recipient can confirm a save. |
| **3 Daemon** | **i** install, **s** start or stop the service, **a** toggle autostart |
| Navigation | **Esc** back, **q** detach outside text input, **Ctrl+C** detach anywhere |

The TUI uses Bubble Tea, Bubbles, Huh and Lip Gloss. Use an 80×24 or larger UTF-8 terminal for best results. Compact mode supports 54×20.

### Filter the current directory

Press **/** and type part of a file or folder name. Matches update as you type, ignoring case. For example, `/trip 2026` finds `Trip 2026/` and `Trip 2026.jpg`. Use **↑/↓** to move through matches and **Enter** to keep the filter and return to navigation. Then use **Space** to toggle a selection or **Enter** to open a folder.

Press **/** again to edit the filter or **Esc** to clear it. Changing directories also clears the filter. Selections stay checked even when hidden by a filter. **.** in navigation mode selects the entire current folder, including files outside the filter.

## Scriptable commands

```sh
tailshare share ./Album ./notes.txt --name "Trip" --expires 7d --max-uses 3
tailshare list
tailshare transfers --json
tailshare inspect "$id"
tailshare links "$id"
tailshare links "$id" --key
tailshare extend "$id" --by 2h
tailshare pause "$id"
tailshare resume "$id"
tailshare revoke "$id"
tailshare remove "$id"
```

Set `id` to the short ID printed by `tailshare list`. Use `--json` on share-management commands for automation. **The output of `share` and `links` contains credentials**, including in JSON. Avoid recording that output in logs, transcripts or shell history. To share a name beginning with a dash, put `--` before the paths.

- Use durations such as `15m`, `24h`, `7d`, or a future RFC 3339 timestamp with a time zone. Deadlines can be up to 365 days ahead. `never` removes time expiry. A duration extension adds to the previous deadline. An absolute extension must move it forward. Connected browsers receive the new deadline.
- `--max-uses 0` removes the visit limit. Values 1–1,000 count authenticated visits across both link and key. Whichever limit is reached first applies. One visit allows many downloads. At the visit limit, existing visits can finish or recover from network loss. Explicit **Disconnect** surrenders the visit. Reloading the page loses the browser's in-memory ticket.
- Pause interrupts active streams and preserves credentials. The expiry clock runs during pause, sleep and downtime. Resume restores the same unexpired invitation. Revoke permanently ends it. Remove clears an ended record. These actions never delete the original files.
- To change the selected root paths or replace a leaked invitation, revoke and create a new share. To update contents within a selected folder, edit the folder normally. Renaming or deleting a selected root hides that path until it returns with the same type. Files are read at transfer time. A file changed during a download fails verification. Refresh and retry to get the new version.

## Privacy and limits

Traffic uses Tailcat's encrypted transport through DERP relays. Relay operators can observe traffic metadata. No file is uploaded to the static site. The daemon exposes only the read-only TailShare protocol on virtual TCP port 1443 and uses a private Unix socket for local management.

- Linux paths are resolved without following symlinks. Hidden components, symbolic links, multiply linked regular files, special files, and the daemon's own private directories cannot be shared. Use unique portable names and avoid case-only collisions. Unsafe or unreadable contents can prevent a listing.
- Browser protocol limits apply per share, including 10,000 files and directories combined, 32 path components and a 4 MiB manifest. For larger trees, use the browser's paginated `tailcat serve files` integration. The daemon supports 32 non-ended shares, four active recipients per share, eight total connections including handshakes, and 64 retained reconnect tickets per share. Abandoned tickets remain until explicit disconnect, expiry or revocation. Prefer finite expiry for long-running publicized shares.
- The daemon stores encrypted records in `$XDG_STATE_HOME/tailshare/state.db` (default `~/.local/state/tailshare`) and the separate local key in `$XDG_CONFIG_HOME/tailshare/master.key` (default `~/.config/tailshare`). Both are private to your Linux user. The socket lives at `$XDG_RUNTIME_DIR/tailshare/control.sock` with the state directory as fallback. A process with your user privileges can read your files, manage shares and decrypt state. Protect backups of both files. Losing the key makes that database unusable. Restoring older state can restore previously revoked capabilities.
- Transfer history is in memory. File contents remain in the original paths. Stopping the daemon takes links offline and does not revoke them. Revoke before uninstalling if you do not intend to restore links.

## Test and build

From the repository root, run

```sh
(cd cli && go test -race ./... && go vet ./...)
npm ci
npm run build
npx playwright install chromium
(cd cli && TAILSHARE_BROWSER_TEST=1 go test -count=1 -timeout=150s -run '^TestBrowser$' ./internal/share)
bash cli/package-linux.sh
```

The browser test starts a private loopback TLS relay, a native sender, and Chromium using the production receiver and synthetic files. It does not contact public peers. The packaging script writes only under `cli/.build/` and a temporary directory. The Pages workflow still publishes only `dist/`.
