#!/usr/bin/env bash
# Build a signed, offline-capable Deck bootstrap and its OTA release files.
set -euo pipefail
if [[ $# != 6 ]]; then
  echo "Usage: $0 VERSION APPIMAGE HTTPS_BASE_URL PRIVATE_KEY PUBLIC_KEY NEW_OUTPUT_DIR" >&2
  exit 2
fi
version=${1#v}
appimage=$(realpath "$2")
base=${3%/}
private=$(realpath "$4")
public=$(realpath "$5")
out=$(realpath -m "$6")
if [[ ! $version =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  echo "Use a stable major.minor.patch version." >&2
  exit 2
fi
if [[ ! $base =~ ^https://[A-Za-z0-9.:/_-]+$ ]]; then
  echo "Use an HTTPS release directory URL (no credentials or query)." >&2
  exit 2
fi
if [[ -e $out || -L $out || ! -f $appimage || ! -f $private || ! -f $public ]]; then
  echo "Require existing AppImage and key files, and a new output directory." >&2
  exit 2
fi
if [[ $(od -An -tx1 -N4 "$appimage" | tr -d ' \n') != 7f454c46 ||
      $(od -An -tx1 -j8 -N3 "$appimage" | tr -d ' \n') != 414902 ]]; then
  echo "Expected a type-2 ELF AppImage." >&2
  exit 2
fi
pub=$(tr -d '\r\n' < "$public")
if [[ ! $pub =~ ^[A-Za-z0-9+/]{43}=$ ]]; then
  echo "Invalid base64 Ed25519 public key." >&2
  exit 2
fi
repo=$(cd "$(dirname "$0")/.." && pwd)
mkdir -p "$(dirname "$out")"
work=$(mktemp -d "$(dirname "$out")/.deck-release.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
umask 077
mkdir -p "$work/output" "$work/archive" "$work/build/cmd"
cp "$appimage" "$work/archive/family-hq-deck.AppImage"
archive="family-hq-deck-${version}-linux-amd64.tar.gz"
tar --format=ustar -czf "$work/output/$archive" -C "$work/archive" family-hq-deck.AppImage
cd "$repo"
go run ./cmd/family-hq-deck-release sign \
  --version "$version" --archive "$work/output/$archive" --url "$base/$archive" \
  --private-file "$private" --public-file "$public" --out-dir "$work/output"

# Compile the standard-library-only companion in an isolated copy. Build the
# small launcher before adding the embedded initial release.
cp -R "$repo/cmd/family-hq-deck" "$work/build/cmd/"
printf 'module github.com/WaylonWalker/family-dashboard\n\ngo 1.23.0\n' > "$work/build/go.mod"
payload="$work/build/cmd/family-hq-deck/bootstrap-payload"
rm -f "$payload/manifest.json" "$payload/manifest.sig" "$payload/release.tar.gz" "$payload/companion"
ldflags="-s -w -X main.bootstrapPublicKey=$pub -X main.bootstrapManifestURL=$base/latest.json -X main.bootstrapSignatureURL=$base/latest.json.sig"
cd "$work/build"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$ldflags" \
  -o "$payload/companion" ./cmd/family-hq-deck
cp "$work/output/latest.json" "$payload/manifest.json"
cp "$work/output/latest.json.sig" "$payload/manifest.sig"
cp "$work/output/$archive" "$payload/release.tar.gz"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$ldflags" \
  -o "$work/output/family-hq-deck-install" ./cmd/family-hq-deck
cp "$public" "$work/output/release.pub"
(
  cd "$work/output"
  sha256sum "$archive" latest.json latest.json.sig family-hq-deck-install release.pub > SHA256SUMS
)
# Never include the private signing key; only the pinned public key is shipped.
# The output starts private. Actual publication is an explicit later action.
mv -T -- "$work/output" "$out"
printf 'Release ready in %s\n' "$out"
