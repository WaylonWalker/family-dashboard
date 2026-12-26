# Native Steam Deck client

The initial Tauri 2 shell provides a mode picker and opens Family HQ and Background TV in separate fullscreen WebView windows. Each webview navigates to the application's own `/kiosk` route, so pairing, authentication, and device settings remain owned by their existing backend. The deployed endpoints were checked before adding them: Family HQ `/kiosk` returned HTTP 200; Background TV `/kiosk` redirected to its pairing/auth flow (HTTP 303). Homelab's Background TV ingress routes `/kiosk`, pairing, kiosk APIs, and media assets to its own service.

## Build

Install Rust, Tauri's Linux prerequisites (GTK/WebKit2GTK development packages), Go, and `just`. Then run:

```sh
cargo check --manifest-path src-tauri/Cargo.toml
cargo tauri build --manifest-path src-tauri/Cargo.toml
just check
```

The standalone bootstrap, desktop entry, signed release staging, atomic activation, explicit rollback and background update checks are implemented. A development AppImage/installer build is wired into CI. The production downloads use a dedicated static release container. User service, dock automation, and hotkeys are not implemented yet. The installer fills missing artwork for existing Steam shortcuts that use the companion. Steam shortcut creation remains in the Steam client. PlatGo's `dist-template/install` and `dist-template/update.sh` provide the reference flow: install under the user's home, stage and validate the new package, retain a backup during directory replacement, and restore it if activation fails. The Family HQ Go companion already verifies signed releases and stages authenticated downloads; those pieces should become the native installer's trust and staging boundary.

## Steam Deck validation still required

Build and install from a user-writable location on a Deck, then launch both modes from the normal KDE application menu in Desktop Mode. Do not modify the Steam library. Pair each application independently. Verify fullscreen video playback, audible autoplay, controller/Steam Input behavior, suspend/resume, and network interruption. If Background TV playback is unreliable in WebKit, use its existing MPV native playback path rather than changing the web frontend. Exercise display hotplug and automatic TV launch only after the companion gains a user-level service and a configurable policy that refuses to interrupt a game or active playback. Verify an update while playback is active remains staged until the user is idle, then test rollback to the previous release.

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
  --manifest https://family.waylonwalker.com/deck/latest.json \
  --signature https://family.waylonwalker.com/deck/latest.json.sig \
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

Always route desktop shortcuts through the stable **Go companion**
`family-hq-deck launch` rather than a version-specific AppImage. The
companion keeps a shared lock until the app exits; activation and rollback
require an exclusive nonblocking lock. Staging remains allowed during
playback. This does not yet detect unrelated Steam games, direct AppImage
launches, or a detached child after its launcher has been killed. An
installation that validates but cannot run on the Deck can be explicitly
rolled back; automatic launch-health rollback is a later milestone. Existing
release files are retained; cleanup policy and updater self-replacement also
remain future work.

The downloadable bootstrap now embeds the initial signed AppImage and the
small stable companion. Test AppImage compatibility, update/rollback and
lock behavior on Deck before enabling any unattended remote activation.

## Downloadable standalone installer

The installer is an ordinary Linux x86-64 executable that runs as your
desktop user. It includes a desktop icon and Steam portrait, wide, hero and
logo artwork for the Family HQ Deck shortcut. Existing custom artwork is kept.

For Gaming Mode, add Family HQ Deck using Steam’s **Add a Non-Steam Game**.
The installer and launcher fill missing images after Steam saves the shortcut.
If a newly added shortcut has blank art, exit Steam to save it. Open Family HQ
Deck from the desktop once or run the companion’s artwork command in Konsole.
It prints how many shortcuts it found. Reopen Steam to refresh the library.

```sh
"${XDG_DATA_HOME:-$HOME/.local/share}/family-hq/bin/family-hq-deck" artwork
```

Re-run the current installer when upgrading from an older companion. In-place
AppImage updates leave the companion installed by the previous bootstrap.
The individual art files are installed in the Family HQ `artwork` directory.
Installation is offline-capable: the binary embeds an initial signed AppImage,
trusted release key, HTTPS update URLs, and a separate small Go launcher.
The initial installer itself must be obtained from a trusted distribution
channel (or independently verified by SHA-256 against its trusted publisher).
An embedded public key is not proof of the bootstrap binary's origin.

From a trusted download, verify the installer checksum and run in Deck
Desktop Mode:

```sh
chmod +x ./family-hq-deck-install
./family-hq-deck-install
```

The application appears in the KDE menu as **Family HQ Deck**. Its .desktop
entry launches the installed small companion, which opens the installed
AppImage. Application and update state are under
`$XDG_DATA_HOME/family-hq` (default `~/.local/share/family-hq`); the
menu entry is in `$XDG_DATA_HOME/applications`. The installer preserves
the existing signing identity, release endpoints and user files on re-run.
No root operations are performed.

On each managed launch the companion first applies a newer verified staged
release if idle. While the app is running it checks signed release metadata
and stages a newer package in the background. Network failures do not prevent
the current app from starting. Staging is cancellable when playback ends.
To manually request an update or rollback, use the installed launcher:

```sh
~/.local/share/family-hq/bin/family-hq-deck update --stage-only
~/.local/share/family-hq/bin/family-hq-deck update
~/.local/share/family-hq/bin/family-hq-deck rollback
```

If a client session is active, an update stays staged. Launch-health rollback,
unrelated game detection, an always-running service, and updating the small
launcher itself are not implemented yet; a newer bootstrap can replace the
launcher without replacing the user's application data.

### Build an authorized release

The private Ed25519 signing seed is created once on the release builder.
Keep it secret, backed up and offline/securely managed. Never commit or include
it in the downloadable installer. Do not generate a fresh production key for
each release, because installed clients pin the original key.

```sh
mkdir -p ~/.config/family-hq-release
chmod 700 ~/.config/family-hq-release
go run ./cmd/family-hq-deck-release keygen \
  --private-file ~/.config/family-hq-release/release.private \
  --public-file ~/.config/family-hq-release/release.pub
```

Build Tauri's Linux x86-64 AppImage (the bundle enables the multimedia
framework for Background TV; test WebKit playback on Deck). Run the
release builder with the *actual* signed distribution directory once
it has been configured:

```sh
bash scripts/build-deck-release.sh 0.1.0 \
  /path/to/Family-HQ-Deck.AppImage \
  https://family.waylonwalker.com/deck \
  ~/.config/family-hq-release/release.private \
  ~/.config/family-hq-release/release.pub \
  dist/deck-release-0.1.0
```

The output contains a versioned tar.gz archive, latest.json, its detached
signature, family-hq-deck-install, release.pub and SHA256SUMS. The build
uses a temporary workspace and does not publish files or modify the live
deployment. Publish the immutable archive before changing the update
metadata; if the manifest and signature are briefly out of sync, clients
reject that check and continue running the existing release.

For a new release, bump the Tauri version and pass the same stable
major.minor.patch version to the builder. Keep the same release key and
URL. A newer signed archive becomes available only after publishing the
new metadata.

Production installation:

```sh
curl -fsS https://family.waylonwalker.com/deck/install.sh -o install.sh
sh install.sh
```

For production publication, use `scripts/build-deck-site.sh VERSION APPIMAGE PRIVATE_KEY PUBLIC_KEY NEW_CONTEXT_DIR`.
Build its Containerfile, push to `registry.wayl.one/family-deck-releases`,
and pin the registry digest in `k8s/deck-releases.yaml`. Argo CD serves the
container through the public `/deck/` ingress routes. Carry earlier versioned
archives and bootstraps into later container contexts so an installer or
manifest fetched just before a rollout can still download its version.
Only the public key belongs in the container context.

The native CI workflow creates an **offline development installer**, signed
with a disposable key and pinned to `https://example.invalid/family-hq-deck`.
It can test install and play after pairing, but it cannot receive production
OTA releases. Test it in an isolated directory rather than the production
install directory:

```sh
chmod +x ./family-hq-deck-install
./family-hq-deck-install install \
  --dir "$HOME/.local/share/family-hq-dev" \
  --desktop-dir "$HOME/.local/share/family-hq-dev/test-menu"
"$HOME/.local/share/family-hq-dev/bin/family-hq-deck" launch-managed \
  --dir "$HOME/.local/share/family-hq-dev"
```

CI also runs a fake-AppImage packaging smoke test in a temporary directory;
that fixture is never a playable release. Runtime decoding, audio and
display automation require physical Steam Deck verification.


## Controller and keyboard navigation

The native launcher reads readable standard Linux gamepad devices (evdev) in
Desktop Mode. It never grabs an input device, changes its permissions, runs as
root, registers a Steam app or requires Steamworks. It discovers newly
connected USB/Bluetooth controllers, applies stick dead zones and repeats
directional actions while held. Input is delivered only to the focused app
window. Keyboard input is always available, including desktop controller
mappings that emit normal key events.

| Action | Controller | Keyboard |
| --- | --- | --- |
| Move focus | D-pad, left stick | Arrow keys (outside form fields) |
| Activate | A (south) | Enter / Space on standard controls |
| Return to launcher / close keyboard | B (east) | Esc |
| Sequential focus | LB / RB | Shift+Tab / Tab |
| Scroll | Right stick | Page Up / Page Down or normal scrolling |
| Open/close on-screen keyboard for selected text field | X (west) | F2; physical typing also works |
| Play/pause HTML media | Y (north) or Start | Media Play/Pause |

The same spatial focus helper runs in both approved kiosk origins. The
webviews retain their own authentication, navigation, form submission and
media logic. The controller keyboard can enter common letters, digits and
punctuation into supported text fields; physical keyboards remain the fallback
for characters outside its layout. Controller Back closes the kiosk window
rather than invoking a browser history navigation. The launcher does not
inject controls into a third-party authentication origin. An on-screen
keyboard is not a substitute for the system IME or a password manager.

A gamepad must expose standard positional buttons and readable evdev nodes.
If no device is readable, keyboard/controller-as-keyboard input still works.
Do not loosen global /dev/input permissions to make this application work.
Some Steam desktop mappings may emit keyboard/mouse events in addition to
evdev; check for double actions on hardware before adjusting mappings.

Run `node --test tests/deck-navigation.test.cjs` and
`cargo test --locked --manifest-path src-tauri/Cargo.toml`. The native CI job
runs these before bundling. Tests cover directional selection, button/axis
mapping and origin restrictions; they do **not** prove real Deck input
permissions, compatibility, focus, pairing, playback or autoplay.
Test on the physical Deck: each control in both kiosks, connected controller
hotplug, stick repeat, editing and the on-screen keyboard, Escape/B return,
focus switching to another application, and sleep/resume. Nonstandard
controllers, pages with custom widgets/canvas/iframes, browser media activation
policies, and third-party login screens may require site-specific handling.
Global hotkeys and dock activation are separate from focused app navigation.

### Uninstall the production client

Close Family HQ Deck. Run the uninstaller as the same desktop user, without
sudo. It removes the application menu entry and moves the default installation
to the trash. The separate WebView data and pairing stay available for reinstall.

```sh
curl -fsS https://family.waylonwalker.com/deck/uninstall.sh -o uninstall.sh
sh uninstall.sh
```

### Follow a Family HQ remote command

In the existing Faro telemetry, filter on the `command_id` returned when a
display command is queued. Look for `kiosk_control_queued` from the sender,
then `remote_control_received` and either `remote_control_applied` or
`remote_control_failed` from the kiosk. Deck WebViews include
`client=family-hq-deck` and `client_version` on those events. An applied
event confirms the UI applied the command. For a camera stream, look for
the separate first-frame event to confirm that video actually arrived.

Background TV uses its own playback heartbeat. It reports the active
playback sequence, pause state, and displayed playback error separately.

### Start menu

The launcher shows the currently running AppImage version. **Check for update**
downloads a verified update without restarting the app. Reopen Family HQ Deck
to activate a staged release. **Uninstall** asks for confirmation and uses the
same local uninstall script as the download page.

The theme selector can apply one palette to the launcher and both kiosk
windows. It affects the Deck's web chrome locally and leaves the services'
stored preferences and Background TV's server-generated graphics alone.

When either kiosk is open, press the controller's **Menu (☰)** button or
**F1** to open the Deck menu. **Resume** dismisses it without reloading the
kiosk. You can also switch directly to the other kiosk or return to the start
menu. If a Steam Input layout sends keyboard keys instead of gamepad buttons,
bind its Menu button to **F1**.

The home screen shows the device clock and uses Family HQ's dashboard colors.
After the paired dashboard has opened, its latest snapshot can flag a sensor
warning or an upcoming departure. These alerts expire locally and stop
refreshing when the dashboard closes. A recent alert can also appear in
Background TV's Deck menu.


The **Cameras** tile opens the paired Family HQ grid. Select a camera to open
its live view. In that view, use **A** to pause or resume and **Left/Right** to
change cameras. The triggers scrub within the stream's seekable window when
available. **B** returns to the grid.

In Background TV, **A** plays or pauses, **X** opens a Family HQ sidebar, **Y** mutes, **B** goes back, and
the D-pad adjusts volume or skips clips. **Left** restarts the current clip
or goes to the previous clip when already near its start. Trigger pressure
controls scrubbing speed. The sidebar resizes the video and shows the clock, alerts, and app shortcuts. **F3** also opens it. Local transport changes affect this Deck. A new
remote display command can return it to linked playback.

The paired Family HQ alert feed runs while the Deck client is open. Kiosks
and the launcher show active sensor warnings and departures within 20 minutes.

Background TV uses **LB / RB** to tune the previous or next channel and **R3**
to open or close the channel guide. Use the D-pad and **A** to select in the guide,
or **B** to close it. With a keyboard, **Page Down / Page Up** tunes channels and
**G** opens the guide.
