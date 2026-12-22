# Desktop App, Cross-Host Federation & Workspace Archives

The standalone `Metis` desktop application embeds the full Metis UI in a native Wails v3 window for **Linux, macOS, and Windows** with **zero listening TCP ports** and **zero OIDC requirement** for offline local workspaces.

---

## Desktop App (Linux, macOS, Windows)

### Default data directories

- **Linux:** `~/.config/Metis`
- **macOS:** `~/Library/Application Support/Metis`
- **Windows:** `%AppData%\Metis`

*(Override anywhere via `METIS_DATA_DIR`.)*

On first launch, Metis initializes your local SQLite WAL database and creates a `0600` key file at `<DataDir>/secret.key` to seal any remote host credentials you add.

### Installing Desktop Builds

Priority platforms supported: **Linux**, **macOS**, and **Windows**.
*(Desktop bundles in pre-1.0 releases are unsigned / unnotarized.)*

**Linux & Omarchy** (requires GTK 3 and WebKitGTK 4.1 runtime libraries):

- **Quick user install (Omarchy & any Linux — adds Metis to Walker / app pickers with no `sudo` required):**

  ```sh
  curl -fsSL https://raw.githubusercontent.com/crueber/metis/main/scripts/install-desktop.sh | sh
  ```

  - Installs `~/.local/bin/metis-desktop`, registers `~/.local/share/applications/metis-desktop.desktop` (with an absolute `Exec=` path so **Walker** (`Super + Space`) and Hyprland launch it cleanly), and installs the full `hicolor` icon theme.
  - Append `-s -- --with-cli` to also install `~/.local/bin/metis` (e.g., for `metis mcp`), or `--uninstall` to remove the app while keeping `${METIS_DATA_DIR:-~/.config/Metis}`. User-local installs work directly with the built-in self-updater.

- **Native Linux packages:** Download from [GitHub Releases](https://github.com/crueber/metis/releases/latest):
  - **Omarchy / Arch Linux:** `sudo pacman -U metis-desktop-*-x86_64.pkg.tar.zst` (pulls `gtk3` and `webkit2gtk-4.1` automatically; remove anytime with `omarchy pkg drop metis-desktop` or `sudo pacman -Rns metis-desktop`)
  - **Debian / Ubuntu:** `sudo apt install ./metis-desktop_*_amd64.deb`
  - **Fedora / RHEL:** `sudo dnf install ./metis-desktop-*.x86_64.rpm`

- **Manual tarball:**

  ```sh
  tar -xzf metis-desktop-*-linux-*.tar.gz
  ./metis-desktop-*/install-desktop.sh   # or run ./metis-desktop-*/metis-desktop directly
  ```

**macOS** (11 or later):

- **DMG installer (recommended):** Download `metis-desktop-<version>-darwin-<arch>.dmg`, open it, and drag `Metis.app` into **Applications**.
- **Archive:** A `.tar.gz` bundle (`metis-desktop-<version>-darwin-<arch>.tar.gz`, also used by the built-in auto-updater) is provided alongside the `.dmg`:

Pre-1.0 macOS builds are ad-hoc signed (not Apple-notarized). If macOS Gatekeeper blocks the first launch after moving `Metis.app` into `/Applications`, click **Open Anyway** in **System Settings → Privacy & Security**, or clear the download quarantine attribute:

```sh
xattr -dr com.apple.quarantine /Applications/Metis.app
```

```sh
tar -xzf metis-desktop-*-darwin-*.tar.gz
open metis-desktop-*/Metis.app
# Drag Metis.app into /Applications (use Open Anyway if Gatekeeper prompts)
```

**Windows:** Extract the `.tar.gz`/zip archive and run `metis-desktop.exe`.

To build locally from source:

```sh
make build-desktop    # writes dist/metis-desktop (and dist/Metis.app on macOS)
make dev              # launches desktop app directly in dev mode
```

### Updating Desktop & Local Installs

- **Desktop app (`Metis.app` / `metis-desktop`):** Checks GitHub Releases once a day for release metadata only (never auto-downloads or auto-installs; opt out anytime in **Settings → Account → Updates** or by setting `METIS_DISABLE_AUTO_UPDATE_CHECK=1`). When a newer version is available, a bottom-right toast lets you click **Update & Restart** (which verifies, installs, and relaunches Metis automatically) or **Snooze** until the next daily check (or **Details** if the install location is read-only or unsigned). You can also open **Settings → Account → Updates** anytime to click **Check for updates** or **Update now** (available across both local and federated workspaces in the desktop app).
- **CLI / local binary (`metis`):** Runs strictly on demand—run `metis update --check` to inspect the latest release, or `metis update` to install it in place.

Every update download is verified fail-closed before touching your installed app or binary:

1. Metis downloads `SHA256SUMS` and `SHA256SUMS.sig` from the pinned `crueber/metis` GitHub Releases over HTTPS.
2. It verifies the Ed25519 `metis-release-v2` signature bound to the target release tag against the embedded release public key (overridable with `METIS_UPDATE_PUBKEY` or `metis update --pubkey`). Unsigned releases or builds without a configured public key fail closed.
3. It verifies the downloaded archive/binary SHA-256 digest, rejects archive path traversal and symlinks during staging, and atomically swaps the replacement (preserving `.bak` rollback on failure and cleaning up Windows `.old` binaries on next launch).

### Keyboard Shortcuts & Native Menu

- **macOS (`Cmd`) / Linux & Windows (`Ctrl`)**:
  - `Cmd+N` / `Ctrl+N`: Create a new page at the current level (sibling of the active page, or top-level when on Home or a root page).
  - `Shift+Cmd+N` / `Shift+Ctrl+N`: Create a new top-level page.
  - `Cmd+/` / `Ctrl+/`: Open or close the **Keyboard shortcuts** cheat sheet modal (also available from the sidebar `?` button and **Help → Keyboard Shortcuts** on macOS).
- **Native desktop integration:** On macOS, **File → New Page**, **File → New Top-Level Page**, and **Help → Keyboard Shortcuts** are bound in the native application menu and emit `metis:shortcut` events directly into the workspace view without triggering system alert beeps. On Windows and Linux desktop builds (and web browsers), global keybinds are handled directly in JS with OS-appropriate labels (`⌘`/`⌥`/`⇧` vs `Ctrl`/`Alt`/`Shift`).

---

## Connecting Desktop & Hosted Web UI to Hosted Workspaces

You can link any remote Metis server from **either** the Desktop app or the Hosted Web UI:

1. Open the **Workspace Switcher** (bottom-left of the sidebar) and click **+ Connect remote server**, or open **Settings → Hosted Servers** (also accessible from the gear button in the switcher).
2. Enter the server URL (e.g., `https://notes.example.com`) and an optional friendly label (e.g., `Team Host`).
3. Leave the OAuth token blank for **OIDC sign-in (Recommended)** — Metis performs RFC 8414 discovery + Dynamic Client Registration, redirects through your server's OIDC login with PKCE `S256`, and seals an auto-refreshing `mts_at_` / `mts_rt_` token pair with XChaCha20-Poly1305 — or paste an `mts_at_...` OAuth Bearer token directly.
4. Connected remote servers and all shared/private workspaces you can access on them appear directly inside your switcher and **Settings → Hosted Servers**, and open seamlessly via `/r/<connID>/...`.

> **Self-hosted LAN/Docker testing:** Outbound federation in hosted `ModeServer` blocks loopback/RFC1918/link-local targets by default to prevent SSRF (set `METIS_FEDERATION_ALLOW_PRIVATE_NETWORK=1` only if you intentionally link private/LAN hosts). Standalone desktop (`metis-desktop`) and `metis mcp` default `--allow-private-network` to `true` so local/split-DNS servers work out of the box (opt out with `--allow-private-network=false` or `METIS_FEDERATION_ALLOW_PRIVATE_NETWORK=0`).

---

## Workspace Archive Export & Import

From **Settings → Workspace → Data export & import**, workspace owners/managers can:

- **Export workspace (.zip):** Download a portable archive of all pages, Markdown files, and uploaded blobs (`Metis.app` opens a native OS Save dialog; web browsers download directly). Passwords, sessions, and secrets are excluded.
- **Import workspace (.zip):** Upload a Metis export archive (`.zip`) to restore pages (preserving parent/child hierarchy), validated blocks, and uploaded attachments into the current workspace.
