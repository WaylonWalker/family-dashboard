# Family HQ on Steam Deck

The Deck client extends the existing Family HQ server rather than rebuilding
its dashboard. The planned native shell will reuse the kiosk surface and QR
pairing. The companion is a small unprivileged Go program, initially
independent of the server and desktop frontend so it can be tested separately.

## Development companion (this change)

```sh
go test -race ./cmd/family-hq-deck
mkdir -p dist
go build -o ./dist/family-hq-deck ./cmd/family-hq-deck
./dist/family-hq-deck displays
```

The command reads DRM connector state and prints connected displays as JSON.
Internal eDP, LVDS and DSI connectors are marked as such. Valid EDIDs are
hashed locally; raw EDID bytes are not emitted. An empty fingerprint means that
the display cannot be identified safely. Matching two identical EDIDs may
require an additional dock identity; never auto-launch on an empty identity.

The CI artifact is a development executable, not a published or signed release.

## PlatGo-style release staging

A future downloadable installer will put a stable launcher in the user's home
directory, with versioned payloads under
`~/.local/share/family-hq/releases/`. No read-only SteamOS system partition
changes or sudo should be required.

The companion can stage authenticated release archives without extracting,
installing or running them during the download step:

```sh
family-hq-deck stage-release \
  --manifest https://family.waylonwalker.com/releases/latest.json \
  --signature https://family.waylonwalker.com/releases/latest.json.sig \
  --public-key-file ~/.config/family-hq/release.pub
```

The above URLs are proposed, not deployed. The release publisher must generate
the signing key securely and embed or provision the trusted public key through
the installer. Never download the public key from the same untrusted update
response and trust it automatically.

Manifest schema (example values only):

```json
{
  "schema": 1,
  "version": "0.1.0",
  "platform": "linux-amd64",
  "url": "https://family.waylonwalker.com/releases/0.1.0-linux-amd64.tar.gz",
  "sha256": "<64 lowercase hex characters>",
  "size_bytes": 123456
}
```

Sign the exact manifest bytes using Ed25519, publish the detached signature
as standard base64, and ship the base64 raw public key with the installer.
The companion verifies that signature before requesting the artifact and
checks the signed size and SHA-256 before atomically staging the archive,
manifest and detached signature together under
`$XDG_DATA_HOME/family-hq/staged` (default `~/.local/share`, overridable with
`--dir`). Downloads must use HTTPS and have bounded sizes. Invalid updates
leave existing staged files untouched. Staging does not activate any version.
See [signed AppImage activation](steam-deck-native.md#signed-appimage-activation-companion)
for the separate activation, rollback and launcher commands.

## Subsequent PRs

1. Test the existing native Tauri window with the authentic existing kiosk page,
   Steam Input, hardware-accelerated playback and a no-privilege webview.
2. Validate the implemented single-AppImage staging/activation/rollback
   protocol on Deck hardware. Add a launch-health check, update polling and
   secure launcher self-replacement; preserve the high-water mark.
3. Validate the standalone downloadable bootstrap, desktop entry and managed
   update flow on SteamOS. Add an uninstall action that preserves user data.
   Existing Steam shortcuts receive artwork from the installer or launcher.
4. Add a user service with dock transition debouncing, display enrollment,
   safe idle checks and launch/exit semantics. Do not interrupt active games.
5. Extend paired-device management with narrowly scoped signed-release version
   reporting and update requests (never arbitrary shell commands). Apply
   updates only between sessions, and test with the latest canonical Forgejo
   branch before deploying.

Server UI, auth, production ingress, deployment and signing keys are unchanged
by the initial companion change.
