#!/bin/sh
set -eu

if [ "$#" -ne 3 ]; then
    echo 'usage: fetch-cli.sh <amd64|arm64> <version> <output-directory>' >&2
    exit 2
fi
arch=$1
version=$2
out=$3
case "$arch" in amd64|arm64) ;; *) exit 2 ;; esac
printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
base="https://github.com/larksuite/cli/releases/download/v$version"
archive="lark-cli-$version-linux-$arch.tar.gz"
download() {
    curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
        --retry 3 --max-time 60 --output "$2" "$1"
}
download "$base/checksums.txt" "$work/checksums.txt"
download "$base/$archive" "$work/$archive"
expected=$(awk -v name="$archive" '
    $2 == name { checksum = $1; matches++ }
    END { if (matches != 1) exit 1; print checksum }
' "$work/checksums.txt")
printf '%s\n' "$expected" | grep -Eq '^[0-9a-f]{64}$'
(
    cd "$work"
    if command -v sha256sum >/dev/null 2>&1; then
        printf '%s  %s\n' "$expected" "$archive" | sha256sum -c -
    else
        printf '%s  %s\n' "$expected" "$archive" | shasum -a 256 -c -
    fi
)

mkdir -p "$out"
tar -xOzf "$work/$archive" lark-cli > "$out/lark-cli"
tar -xOzf "$work/$archive" LICENSE > "$out/LICENSE"
chmod 0755 "$out/lark-cli"
