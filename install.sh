#!/bin/sh
# Install the latest dblaunch release:
#   curl -fsSL https://raw.githubusercontent.com/zelmario/dblaunch/main/install.sh | sh
# DBLAUNCH_VERSION=v0.1.0 picks a release, DBLAUNCH_INSTALL_DIR the directory
# (default ~/.local/bin).
set -eu

repo=zelmario/dblaunch
dir=${DBLAUNCH_INSTALL_DIR:-$HOME/.local/bin}
version=${DBLAUNCH_VERSION:-latest}

os=$(uname -s)
case $os in
  Linux|Darwin) ;;
  *) echo "dblaunch: no build for $os; on Windows, download the zip from https://github.com/$repo/releases" >&2; exit 1 ;;
esac
case $(uname -m) in
  x86_64|amd64) arch=x86_64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "dblaunch: no build for $(uname -m)" >&2; exit 1 ;;
esac

if [ "$version" = latest ]; then
  base=https://github.com/$repo/releases/latest/download
else
  base=https://github.com/$repo/releases/download/$version
fi
archive=dblaunch_${os}_${arch}.tar.gz

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
echo "Downloading $base/$archive"
curl -fsSL -o "$tmp/$archive" "$base/$archive"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt"

want=$(grep " $archive\$" "$tmp/checksums.txt" | cut -d' ' -f1)
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp/$archive" | cut -d' ' -f1)
else
  got=$(shasum -a 256 "$tmp/$archive" | cut -d' ' -f1)
fi
if [ -z "$want" ] || [ "$want" != "$got" ]; then
  echo "dblaunch: checksum mismatch for $archive" >&2
  exit 1
fi

tar -xzf "$tmp/$archive" -C "$tmp" dblaunch
mkdir -p "$dir"
mv "$tmp/dblaunch" "$dir/dblaunch"
chmod +x "$dir/dblaunch"
echo "Installed $("$dir/dblaunch" --version) in $dir"

case ":$PATH:" in
  *":$dir:"*) ;;
  *) echo "Add $dir to your PATH, for example: echo 'export PATH=\"$dir:\$PATH\"' >> ~/.bashrc" ;;
esac
