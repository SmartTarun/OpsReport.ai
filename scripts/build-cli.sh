#!/usr/bin/env bash
# Builds the Ops-release.ai command line for Windows, macOS and Linux:
#   scripts/build-cli.sh [version]          -> dist/cli/
# Each archive holds opsrelease (and oprelease, its earlier name) plus the
# licence; SHA256SUMS lists every archive. Needs Go and Python 3 (to pack).
set -euo pipefail
cd "$(dirname "$0")/.."
version="${1:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
out=dist/cli
rm -rf "$out" && mkdir -p "$out"
targets="windows/amd64 windows/arm64 darwin/amd64 darwin/arm64 linux/amd64 linux/arm64"
for t in $targets; do
  os=${t%/*} arch=${t#*/} ext=""
  [ "$os" = windows ] && ext=.exe
  dir="$out/opsrelease_${os}_${arch}"
  mkdir -p "$dir"
  for name in opsrelease oprelease; do
    (cd core && CGO_ENABLED=0 GOOS=$os GOARCH=$arch GOWORK=off go build -trimpath \
      -ldflags "-s -w -X github.com/SmartTarun/OpsReport.ai/core/pkg/cli.Version=$version" \
      -o "../$dir/$name$ext" "./cmd/$name")
  done
  cp LICENSE "$dir/" 2>/dev/null || cp core/LICENSE "$dir/" 2>/dev/null || true
  echo "built $os/$arch"
done
py=""
for c in python3 python py; do
  if command -v "$c" >/dev/null 2>&1 && "$c" -c "import sys" >/dev/null 2>&1; then py=$c; break; fi
done
[ -n "$py" ] || { echo "build-cli.sh: needs Python 3 to pack the archives" >&2; exit 1; }
"$py" - "$out" <<'PY'
import hashlib, os, sys, tarfile, zipfile
out = sys.argv[1]
sums = []
for d in sorted(os.listdir(out)):
    src = os.path.join(out, d)
    if not os.path.isdir(src):
        continue
    if "_windows_" in d:
        arc = src + ".zip"
        with zipfile.ZipFile(arc, "w", zipfile.ZIP_DEFLATED) as z:
            for f in sorted(os.listdir(src)):
                z.write(os.path.join(src, f), f)
    else:
        arc = src + ".tar.gz"
        with tarfile.open(arc, "w:gz") as t:
            for f in sorted(os.listdir(src)):
                info = t.gettarinfo(os.path.join(src, f), f)
                info.mode = 0o755 if f.startswith("op") else 0o644
                info.uid = info.gid = 0
                info.uname = info.gname = ""
                with open(os.path.join(src, f), "rb") as fh:
                    t.addfile(info, fh)
    h = hashlib.sha256(open(arc, "rb").read()).hexdigest()
    sums.append(f"{h}  {os.path.basename(arc)}\n")
open(os.path.join(out, "SHA256SUMS"), "w", newline="\n").writelines(sums)
print("".join(sums), end="")
PY
echo "version $version in $out"
