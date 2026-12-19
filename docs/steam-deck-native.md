# Native Steam Deck client

The initial Tauri 2 shell provides a mode picker and opens Family HQ and Background TV in separate fullscreen WebView windows. Each webview navigates to the application's own `/kiosk` route, so pairing, authentication, and device settings remain owned by their existing backend. The deployed endpoints were checked before adding them: Family HQ `/kiosk` returned HTTP 200; Background TV `/kiosk` redirected to its pairing/auth flow (HTTP 303). Homelab's Background TV ingress routes `/kiosk`, pairing, kiosk APIs, and media assets to its own service.

## Build

Install Rust, Tauri's Linux prerequisites (GTK/WebKit2GTK development packages), Go, and `just`. Then run:

```sh
cargo check --manifest-path src-tauri/Cargo.toml
cargo tauri build --manifest-path src-tauri/Cargo.toml
just check
```

The production Tauri bundle, downloadable installer, release publishing, user service, Steam registration/artwork, dock automation, and controller hotkeys are not implemented yet. The companion now implements signed release staging, atomic activation, and explicit rollback (below). PlatGo's `dist-template/install` and `dist-template/update.sh` provide the reference flow: install under the user's home, stage and validate the new package, retain a backup during directory replacement, and restore it if activation fails. The Family HQ Go companion already verifies signed releases and stages authenticated downloads; those pieces should become the native installer's trust and staging boundary.

## Steam Deck validation still required

Build and install from a user-writable location on a Deck, then launch both modes from Desktop Mode and add the launcher to Steam for Gaming Mode. Pair each application independently. Verify fullscreen video playback, audible autoplay, controller/Steam Input behavior, suspend/resume, and network interruption. If Background TV playback is unreliable in WebKit, use its existing MPV native playback path rather than changing the web frontend. Exercise display hotplug and automatic TV launch only after the companion gains a user-level service and a configurable policy that refuses to interrupt a game or active playback. Verify an update while playback is active remains staged until the user is idle, then test rollback to the previous release.

No Deck hardware was available for these runtime checks in this development environment.

## Signed AppImage activation (companion)

The first activation protocol now supports a stable signed tar.gz release
containing **exactly one regular file named `family-hq-deck.AppImage` at its
root**. It does not yet publish an installer or signing key. Build and bundle
the Tauri AppImage, rename it to this filename, and create the archive with
`tar -czf release.tar.gz family-hq-deck.AppImage`. Use a stable
`major.minor.patch` version in the signed manifest; prereleases are not yet
supported by activation.

The companion stages an authenticated archive together with the original
manifest and detached signature. It checks them again before installation.
Example commands (release URLs and the locally trusted key must be provisioned
by an authorized publisher):

```sh
archive=$(family-hq-deck stage-release \
  --manifest https://family.waylonwalker.com/releases/latest.json \
  --signature https://family.waylonwalker.com/releases/latest.json.sig \
  --public-key-file ~/.config/family-hq/release.pub)
family-hq-deck activate-release --staged "$(dirname "$archive")" \
  --public-key-file ~/.config/family-hq/release.pub
family-hq-deck launch
family-hq-deck rollback
```

The install root defaults to `$XDG_DATA_HOME/family-hq` (or
`~/.local/share/family-hq`); activation, launch and rollback accept
`--dir` to isolate testing. Each activated AppImage is kept under a
version-and-content-specific release directory. A single atomically replaced
`state.json` records the active release, last installed release, and highest
accepted stable version. Failed validation/extraction leaves the active state
unchanged. The explicit rollback command switches between the two installed
releases without lowering the high-water mark, preventing an ordinary
automatic update from replaying a signed old package.

Always route Steam and desktop shortcuts through the stable **Go companion**
`family-hq-deck launch` rather than a version-specific AppImage. The
companion keeps a shared lock until the app exits; activation and rollback
require an exclusive nonblocking lock. Staging remains allowed during
playback. This does not yet detect unrelated Steam games, direct AppImage
launches, or a detached child after its launcher has been killed. An
installation that validates but cannot run on the Deck can be explicitly
rolled back; automatic launch-health rollback is a later milestone. Existing
release files are retained; cleanup policy and updater self-replacement also
remain future work.

The next step is a downloadable bootstrap containing the stable Go launcher,
trusted release key, an initial signed release and Steam/Desktop shortcuts.
Test AppImage compatibility, update/rollback and lock behavior on the Deck
before enabling any unattended remote activation.
