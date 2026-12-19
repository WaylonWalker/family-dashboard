#!/bin/sh
set -eu

if [ "$(id -u)" -eq 0 ]; then
    echo 'Run the Family HQ Deck uninstaller as the user who installed it.' >&2
    exit 1
fi

wait_seconds=0
case "${1:-}" in
    '') ;;
    --wait-for-exit) wait_seconds=15 ;;
    *) echo 'Unknown uninstall option.' >&2; exit 1 ;;
esac

data_home=${XDG_DATA_HOME:-"$HOME/.local/share"}
case "$data_home" in
    /*) ;;
    *) echo 'XDG_DATA_HOME must be an absolute path.' >&2; exit 1 ;;
esac
root="$data_home/family-hq"
desktop="$data_home/applications/com.waylonwalker.familyhqdeck.desktop"

if [ -e "$root" ] || [ -L "$root" ]; then
    if [ -L "$root" ] || [ ! -x "$root/bin/family-hq-deck" ] ||
        [ ! -f "$root/update.json" ] || [ ! -f "$root/release.lock" ]; then
        echo "Could not confirm a Family HQ Deck installation at $root." >&2
        exit 1
    fi
    exec 9<"$root/release.lock"
    if ! flock -x -w "$wait_seconds" 9; then
        echo 'Close Family HQ Deck and wait for any active update to finish.' >&2
        exit 1
    fi
    if ! gio trash -- "$root"; then
        recovery=$(mktemp -d "$data_home/family-hq-uninstalled.XXXXXX")
        mv -- "$root" "$recovery/"
        printf 'Install files moved to %s\n' "$recovery"
    fi
fi

rm -f -- "$desktop"
echo 'Family HQ Deck is uninstalled. WebView data and pairing were preserved.'
