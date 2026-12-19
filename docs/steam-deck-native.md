# Native Steam Deck client

The initial Tauri 2 shell provides a mode picker and opens Family HQ and Background TV in separate fullscreen WebView windows. Each webview navigates to the application's own `/kiosk` route, so pairing, authentication, and device settings remain owned by their existing backend. The deployed endpoints were checked before adding them: Family HQ `/kiosk` returned HTTP 200; Background TV `/kiosk` redirected to its pairing/auth flow (HTTP 303). Homelab's Background TV ingress routes `/kiosk`, pairing, kiosk APIs, and media assets to its own service.

## Build

Install Rust, Tauri's Linux prerequisites (GTK/WebKit2GTK development packages), Go, and `just`. Then run:

```sh
cargo check --manifest-path src-tauri/Cargo.toml
cargo tauri build --manifest-path src-tauri/Cargo.toml
just check
```

The production Tauri bundle, downloadable installer, signed OTA manifest, atomic activation, rollback, user service, Steam registration/artwork, dock automation, and controller hotkeys are not implemented yet. PlatGo's `dist-template/install` and `dist-template/update.sh` provide the reference flow: install under the user's home, stage and validate the new package, retain a backup during directory replacement, and restore it if activation fails. The Family HQ Go companion already verifies signed releases and stages authenticated downloads; those pieces should become the native installer's trust and staging boundary.

## Steam Deck validation still required

Build and install from a user-writable location on a Deck, then launch both modes from Desktop Mode and add the launcher to Steam for Gaming Mode. Pair each application independently. Verify fullscreen video playback, audible autoplay, controller/Steam Input behavior, suspend/resume, and network interruption. If Background TV playback is unreliable in WebKit, use its existing MPV native playback path rather than changing the web frontend. Exercise display hotplug and automatic TV launch only after the companion gains a user-level service and a configurable policy that refuses to interrupt a game or active playback. Verify an update while playback is active remains staged until the user is idle, then test rollback to the previous release.

No Deck hardware was available for these runtime checks in this development environment.
