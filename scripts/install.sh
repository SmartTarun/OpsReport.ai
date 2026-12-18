#!/bin/sh
# Installs the Ops-release.ai command line (opsrelease, and oprelease, its
# earlier name) on macOS or Linux, for the current user. No sudo needed.
#
#   curl -fsSL https://raw.githubusercontent.com/SmartTarun/OpsReport.ai/main/scripts/install.sh | sh
#   sh install.sh --version v1.2.3        a published release
#   sh install.sh --from dist/cli         archives you built (scripts/build-cli.sh)
#   sh install.sh --dir /usr/local/bin    somewhere else (default ~/.local/bin)
#
# The archive's SHA-256 is checked against the release's SHA256SUMS before
# anything is installed.
set -eu
repo="SmartTarun/OpsReport.ai"
version=latest from="" dir="${HOME}/.local/bin"
while [ $# -gt 0 ]; do
  case "$1" in
    --version) version="$2"; shift 2 ;;
    --from) from="$2"; shift 2 ;;
    --dir) dir="$2"; shift 2 ;;
    -h|--help) sed -n '2,12p' "$0"; exit 0 ;;
    *) echo "install.sh: unknown option $1" >&2; exit 2 ;;
  esac
done
case "$(uname -s)" in Linux) os=linux ;; Darwin) os=darwin ;; *) echo "install.sh: use install.ps1 on Windows" >&2; exit 1 ;; esac
case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) echo "install.sh: unsupported CPU $(uname -m)" >&2; exit 1 ;; esac
name="opsrelease_${os}_${arch}.tar.gz"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT

if [ -n "$from" ]; then
  cp "$from/$name" "$from/SHA256SUMS" "$tmp/"
else
  if [ "$version" = latest ]; then base="https://github.com/$repo/releases/latest/download"; else base="https://github.com/$repo/releases/download/$version"; fi
  echo "Downloading $name ($version)"
  curl -fsSL -o "$tmp/$name" "$base/$name"
  curl -fsSL -o "$tmp/SHA256SUMS" "$base/SHA256SUMS"
fi
want="$(grep " $name\$" "$tmp/SHA256SUMS" | cut -d' ' -f1)"
if command -v sha256sum >/dev/null 2>&1; then got="$(sha256sum "$tmp/$name" | cut -d' ' -f1)"; else got="$(shasum -a 256 "$tmp/$name" | cut -d' ' -f1)"; fi
if [ -z "$want" ] || [ "$want" != "$got" ]; then echo "install.sh: checksum mismatch for $name; nothing installed" >&2; exit 1; fi

tar -xzf "$tmp/$name" -C "$tmp"
mkdir -p "$dir"
for b in opsrelease oprelease; do install -m 0755 "$tmp/$b" "$dir/$b"; done
echo "Installed $("$dir/opsrelease" version) in $dir"
case ":$PATH:" in *":$dir:"*) ;; *) echo "Add $dir to your PATH, e.g.: echo 'export PATH=\"$dir:\$PATH\"' >> ~/.profile" ;; esac
echo "Next: opsrelease login --server https://<your server>"
