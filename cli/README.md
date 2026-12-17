# TailShare for Linux, macOS and Windows

Share live files and folders with anyone who has a browser. The Go daemon serves the original files from your account over Tailcat. With the user service installed and running, you can close the terminal and the sender’s browser. Your computer must stay awake, online, and able to read the selected paths.

This creates a new invitation. It cannot take over an existing browser session. The recipient opens the link in [TailShare](https://apoindevster.github.io/TailShare/) or pastes the key into **Receive files**. They need no installation. The daemon speaks TailShare's browser protocol. For an inbox or an SFTP client, use the separate upstream `tailcat recv` or `tailcat serve files` commands.

## Install

TailShare targets AMD64 (Intel and AMD x86-64) and ARM64 (including Apple Silicon) on all three platforms. Use the native terminal for your OS. Windows builds run directly in PowerShell or Windows Terminal.

| Host | Background service | Local state |
| --- | --- | --- |
| Linux 5.6+ with `openat2` | systemd user unit | XDG state and config directories |
| macOS | launchd LaunchAgent in the logged-in GUI session | `~/Library/Application Support/TailShare/` |
| Windows 10/11 | Task Scheduler logon task for the current user | `%LOCALAPPDATA%\TailShare` on a volume with ACLs |

For macOS, Windows or SSH, use v0.2.0 or later. With Go 1.27.5 or automatic toolchain downloads enabled, run the same command on each platform.

```sh
go install -trimpath github.com/apoindevster/TailShare/cli/cmd/tailshare@latest
```

Go installs into `GOBIN` when set and otherwise the first `GOPATH` entry's `bin` directory. Put that directory on your PATH. The default on Windows is usually `%USERPROFILE%\go\bin`. Run `tailshare --help` to verify the installation.

To build from a source checkout, start at the repository root.

```sh
cd cli
go install -trimpath ./cmd/tailshare
```

For a prebuilt binary, download `SHA256SUMS` and the matching archive from [GitHub Releases](https://github.com/apoindevster/TailShare/releases). Look for `tailshare-linux-ARCH.tar.gz`, `tailshare-darwin-ARCH.tar.gz` (macOS) or `tailshare-windows-ARCH.zip`, replacing `ARCH` with `amd64` or `arm64`. Compare the archive hash with the corresponding line of `SHA256SUMS` using `sha256sum` on Linux, `shasum -a 256` on macOS or `Get-FileHash -Algorithm SHA256` in PowerShell. Extract the executable into a stable directory on your PATH. Archives include this guide and third-party licenses. They have no publisher signature or Apple notarization.

## Start and stop

From your regular account, install the user service and start the daemon now and at login.

```sh
tailshare service install
tailshare service enable --now
tailshare tui
```

`tailshare` with no arguments also opens the manager. Press **q** to detach. You can also open the **3 Daemon** tab to install the service, start or stop it, and toggle login startup. Installation records the absolute executable path. Reinstall the service if you move the binary. Use `tailshare service restart` after upgrading.

| Command | Effect |
| --- | --- |
| `tailshare service status` | Show installation, running state and autostart |
| `tailshare service stop` | Disconnect everyone and take links offline until next start |
| `tailshare service start` | Restore active shares under the original links |
| `tailshare service disable --now` | Stop now and disable login startup |
| `tailshare service uninstall` | Stop, disable and remove the generated service, retaining private state |

User services normally follow your login session. Stopping or disabling the service leaves the database intact. On Windows, stop the running binary before replacing it during an upgrade. The task runs with your interactive token and has no scheduled execution time limit. Windows PowerShell and Task Scheduler must be available. On macOS, allow access to the folders you intend to share. Background access to Desktop, Downloads, Documents and removable volumes can differ from access in Terminal. Test a download after starting the agent.

On Linux, if you need service after the last logout or before login, review your machine's policy and `loginctl show-user "$USER" -p Linger`. An administrator can allow `loginctl enable-linger "$USER"`. This affects **all** of your user services and does not unlock encrypted home directories or prevent sleep. TailShare never changes this setting.

For a foreground session on any OS, run `tailshare daemon` in the foreground under your preferred supervisor and open `tailshare tui` in another terminal as the same user. Stop the foreground process with Ctrl+C. Run only one daemon per state directory.

## Manage shares over SSH

SSH is optional and off by default. The separate `tailshare ssh` process hosts the same Bubble Tea manager through Charm Wish. The normal daemon and login service never open an SSH port. The picker browses files on the host. **Each authorized key grants full TailShare management access**, including the ability to publish readable files, view invitation keys, revoke shares and control the user service. Recipients only need their normal browser invitation.

1. On your management device, choose an SSH key or generate a dedicated one with `ssh-keygen -t ed25519 -f tailshare-admin`. Keep the private key there. Transfer only the `.pub` file to the host over a trusted channel.
2. Save the public key as `tailshare-admin.pub` in a private directory on the host. Use one plain OpenSSH public key per line, without restrictions or certificates. Blank lines and comments are fine. Keep the file under your control. On Unix, use `chmod 600 tailshare-admin.pub`. On Windows, keep the ACL limited to your account, SYSTEM and Administrators.
3. Start the daemon, then run this command as the same user from the directory containing that public key.

```sh
tailshare ssh --authorized-keys tailshare-admin.pub
```

By default it listens on `127.0.0.1:2222`, reachable locally or through your existing secure tunnel. For direct remote access, bind explicitly to a trusted private interface. For example, if the host's VPN address is `100.64.0.10`, run the following on the host.

```sh
tailshare ssh --listen 100.64.0.10:2222 --authorized-keys tailshare-admin.pub
```

Restrict the port to trusted devices using the VPN or host firewall. On your management device, connect with the fixed username `tailshare`. Compare the SSH host fingerprint with the one printed by TailShare before accepting it.

```sh
ssh -t -p 2222 -i tailshare-admin tailshare@100.64.0.10
```

Press **q** to detach. **Ctrl+C** in the hosting terminal stops SSH and disconnects managers. Both leave the file daemon running. The SSH process reads its key list at startup. Stop it, edit the list and restart it to revoke a manager. Protect the persistent `ssh-host.key` in the config directory. To keep SSH up after closing the hosting terminal, supervise the separate command with your own user process manager and use an absolute key-list path.

Only interactive terminal sessions are accepted. Passwords, arbitrary commands, file-transfer subsystems and port forwarding are disabled. Use your terminal's paste shortcut. Link copying uses OSC 52 on the connecting terminal and **v** reveals the link if copying is unavailable.

The SSH server accepts up to 16 connections and 16 simultaneous terminal channels in total. Multiple windows on one connection count separately. Closing a window stops its TUI. Connections time out after 30 minutes of inactivity or 8 hours total.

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

The CLI and TUI check the environment first, then the `web-url` file in the platform config directory (normally `~/.config/tailshare` on Linux), then the project's GitHub Pages URL. No service restart is needed. An invalid URL, including one containing credentials, a query or a fragment, is rejected before a share is created.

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

On Windows, go up from a drive root to list local fixed and removable drives. Press **Enter** to open one. Select a file or folder below the root. Network shares, mapped network drives, junctions and other reparse points are excluded.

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

Traffic uses Tailcat's encrypted transport through DERP relays. Relay operators can observe traffic metadata. No file is uploaded to the static site. The daemon exposes only the read-only TailShare protocol on virtual TCP port 1443 and uses a private Unix socket on Linux and macOS or a local, user-restricted named pipe on Windows.

- Paths are opened without following symlinks. Dot-prefixed components, symbolic links, multiply linked regular files, special files, and the daemon's own private directories cannot be shared. Use unique portable names and avoid case-only collisions. Unsafe or unreadable contents can prevent a listing.
- Browser protocol limits apply per share, including 10,000 files and directories combined, 32 path components and a 4 MiB manifest. For larger trees, use the browser's paginated `tailcat serve files` integration. The daemon supports 32 non-ended shares, four active recipients per share, eight total connections including handshakes, and 64 retained reconnect tickets per share. Abandoned tickets remain until explicit disconnect, expiry or revocation. Prefer finite expiry for long-running publicized shares.
- On Linux the daemon stores encrypted records in `$XDG_STATE_HOME/tailshare/state.db` (default `~/.local/state/tailshare`) and the separate local key in `$XDG_CONFIG_HOME/tailshare/master.key` (default `~/.config/tailshare`). Both are private to your Linux user. The socket lives at `$XDG_RUNTIME_DIR/tailshare/control.sock` with the state directory as fallback. On macOS and Windows the state and config files share the per-user directory in the table above. A process with your user privileges can read your files, manage shares and decrypt state. Protect backups of both files. Losing the key makes that database unusable. Restoring older state can restore previously revoked capabilities.
- Transfer history is in memory. File contents remain in the original paths. Stopping the daemon takes links offline and does not revoke them. Revoke before uninstalling if you do not intend to restore links.

## Test and build

From the repository root, run

```sh
(cd cli && go test -race ./... && go vet ./...)
npm ci
npm run build
npx playwright install chromium
(cd cli && TAILSHARE_BROWSER_TEST=1 go test -count=1 -timeout=150s -run '^TestBrowser$' ./internal/share)
bash cli/package.sh
```

The browser test starts a private loopback TLS relay, a native sender, and Chromium using the production receiver and synthetic files. It does not contact public peers. Run the packaging script on Linux with GNU tar, zip and sha256sum installed. It writes only under `cli/.build/` and a temporary directory. The Pages workflow still publishes only `dist/`.

### Performance checks

For repeatable measurements, use an otherwise idle machine. After the browser setup above, run these commands from the repository root.

```sh
cd cli
GOMAXPROCS=8 go test -run '^$' -bench '^Benchmark(PickerFirstFilter|PickerFilter|Catalog|Stream)$' -benchmem -benchtime=500ms -count=5 -p=1 ./...
TAILSHARE_BROWSER_TEST=1 TAILSHARE_BROWSER_PERF=1 go test -v -count=1 -timeout=150s -run '^TestBrowser$' ./internal/share
```

The Go benchmarks measure initial and repeated searches, warm directory scans, and sender work through an in-memory pipe. The largest case creates a 1 GiB sparse file. `B/op` counts cumulative allocations per operation. The browser test times three 32 MiB downloads through the local relay and checks the saved bytes after each download. See the [verification record](../TESTING.md#sender-review-and-performance-2026-12-16) for measurements and limitations.
