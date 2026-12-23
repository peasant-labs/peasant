# Installing Peasant on WSL (Windows Subsystem for Linux)

Peasant runs under **WSL2** using its Linux binaries: WSL2 is a real Linux kernel, so
they run unmodified. Install exactly as you would on native Linux, then read the
WSL-specific caveats below.

> **Not using WSL?** A native `peasant.exe` is published for Windows amd64 — see
> [windows.md](windows.md). Prefer the native build when your agent sessions and
> repositories live on the Windows filesystem; prefer WSL when they live inside the
> WSL filesystem, for the reasons in
> [Keep agent data inside the WSL filesystem](#3-keep-agent-data-inside-the-wsl-filesystem).

## Install

WSL2 distros are Linux, so follow the matching guide for your distro:

- **Ubuntu/Debian-WSL** (the default) → [ubuntu.md](ubuntu.md) (`.deb` or tarball)
- **Fedora-WSL** → `sudo dnf install ./peasant_<version>_linux_<arch>.rpm`
- **Arch-WSL** → [arch.md](arch.md)
- Any distro → the raw `peasant_<version>_linux_<arch>.tar.gz` tarball

Pick the architecture matching `uname -m` (`x86_64` → amd64, `aarch64` → arm64).

## WSL-specific caveats

### 1. Opening the browser (`peasant web start`, `peasant village login`)

Peasant opens your browser via the `$BROWSER` → `xdg-open` → `wslview` chain. Stock
WSL distros have **no `xdg-open`** (no desktop stack). Install `wslu` so the chain can
fall back to `wslview`, which opens your **Windows** browser:

```bash
sudo apt install wslu        # Ubuntu/Debian-WSL; dnf/pacman on other distros
```

If no launcher is found, Peasant now prints an **actionable error** and the URL to
open manually — it no longer fails silently. You can always copy the printed URL into
your Windows browser by hand.

### 2. Reaching the dashboard from Windows

`peasant web start` binds the dashboard port and accepts loopback connections. Under
WSL2's default **NAT** networking, Windows auto-forwards `localhost:<port>` into the
distro, and under **mirrored** networking (Windows 11 22H2+) localhost is shared
outright. Either way, open the exact `http://localhost:<port>` address that `peasant
web start` prints when it starts (the default port is `8690`, and `--port` changes it)
in your Windows browser.

If it doesn't connect, check the **Hyper-V firewall** (mirrored mode) as the first
troubleshooting step.

### 3. Keep agent data inside the WSL filesystem

Peasant ingests the agent transcripts of the **WSL-side** tools (`~/.claude/projects`,
etc.). If you run Claude Code / OpenCode on the **Windows** side, those transcripts
live under `/mnt/c/Users/<you>/.claude`. Peasant can read them with
`--source-path /mnt/c/Users/<you>/.claude`, but the `/mnt/c` 9p mount is **slow** and
has coarser modification-time semantics, so keep data WSL-side when you can.

### 4. Restarting after `wsl --shutdown`

`wsl --shutdown` kills a `web start --background` server **without** removing its PID
file. Before starting again on the same port, run `peasant web stop` (it cleans up the
stale PID file), then `peasant web start`.

## Reinstalling or upgrading

WSL has no separate Peasant install channel. Reinstall or upgrade through the underlying distro
guide you followed: a Debian package uses `apt install` for in-place replacement, a raw tarball
uses the guide's `sudo install` step, an RPM uses `dnf`, and an AUR package uses `pacman` or its
AUR helper. These package or binary replacements do not remove Peasant's configuration, database,
ingested data, or state.

## Verify and start guided setup

After the underlying install guide's `peasant version` check succeeds, run the guided setup wizard:

```bash
peasant version
peasant kickstart
```

For a later setup run, read [kickstart rerun and reset behavior](../KICKSTART.md#reset-and-standalone-boundaries).

## Notes

- All state stays inside the WSL distro (`~/.config|.local/share|.local/state/peasant`),
  reachable from Windows only via `\\wsl$\<distro>\…`.
- No systemd required: `web start --background` daemonizes via fork + PID file and `web stop` falls
  back to SIGTERM, so it works on both systemd and `systemd=false` distros.
