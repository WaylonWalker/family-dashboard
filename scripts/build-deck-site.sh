#!/usr/bin/env bash
# Prepare the public files and container context for a signed Deck release.
set -euo pipefail
if [[ $# != 5 ]]; then
  echo "Usage: $0 VERSION APPIMAGE PRIVATE_KEY PUBLIC_KEY NEW_CONTEXT_DIR" >&2
  exit 2
fi

version=${1#v}
context=$(realpath -m "$5")
repo=$(cd "$(dirname "$0")/.." && pwd)
if [[ -e $context || -L $context ]]; then
  echo "The container context must be a new directory." >&2
  exit 2
fi

"$repo/scripts/build-deck-release.sh" "$version" "$2" \
  https://family.waylonwalker.com/deck "$3" "$4" "$context/deck"
cd "$context/deck"
mv family-hq-deck-install "family-hq-deck-install-$version"
checksum=$(sha256sum "family-hq-deck-install-$version" | cut -d ' ' -f 1)
sed -e "s/@VERSION@/$version/g" -e "s/@SHA256@/$checksum/g" \
  "$repo/scripts/deck-site/install.sh.in" > install.sh
cp "$repo/scripts/deck-site/uninstall.sh" ./uninstall.sh
cp "$repo/scripts/deck-site/index.html" ./index.html
sha256sum "family-hq-deck-$version-linux-amd64.tar.gz" latest.json latest.json.sig \
  "family-hq-deck-install-$version" install.sh release.pub uninstall.sh index.html > SHA256SUMS
chmod 644 ./*
chmod 755 "$context/deck"
cp "$repo/scripts/deck-site/Containerfile" "$repo/scripts/deck-site/nginx.conf" "$context/"
