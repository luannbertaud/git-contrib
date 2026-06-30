#!/bin/sh
# run.sh — download the latest git-contrib release and run it.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/luannbertaud/git-contrib/main/run.sh | sh
#
# Any arguments are forwarded to git-contrib. With `curl | sh` use `-s --`:
#   curl -fsSL .../run.sh | sh -s -- --top 10 /path/to/repo
#
# With no arguments it analyzes the current directory.
set -eu

REPO="luannbertaud/git-contrib"
BIN="git-contrib"

# --- detect platform -------------------------------------------------------
os="$(uname -s | tr '[:upper:]' '[:lower:]')"
arch="$(uname -m)"
case "$arch" in
  x86_64 | amd64) arch="amd64" ;;
  aarch64 | arm64) arch="arm64" ;;
  *) echo "run.sh: unsupported architecture: $arch" >&2; exit 1 ;;
esac
case "$os" in
  linux | darwin) ;;
  *) echo "run.sh: unsupported OS: $os (use the Windows binary manually)" >&2; exit 1 ;;
esac

asset="${BIN}_${os}_${arch}"
url="https://github.com/${REPO}/releases/latest/download/${asset}"

# --- download into a temp dir ---------------------------------------------
tmp="$(mktemp -d "${TMPDIR:-/tmp}/git-contrib.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
out="${tmp}/${BIN}"

echo "run.sh: downloading ${asset} from latest release..." >&2
if ! curl -fsSL --proto '=https' "$url" -o "$out"; then
  echo "run.sh: download failed from $url" >&2
  echo "run.sh: is there a published release with that asset?" >&2
  exit 1
fi
chmod +x "$out"

# --- run against the repo --------------------------------------------------
# No args -> analyze the current directory (the binary defaults repo-path to ".").
"$out" "$@"
