#!/bin/sh
# Installs istack from its GitHub release. It downloads the build for this machine, checks it
# against the release's checksums, and puts it in a folder on your PATH.
#
#   curl -fsSL https://raw.githubusercontent.com/irakli941/istack-cli/main/install.sh | sh
#
# ISTACK_VERSION picks a release, such as v0.1.0. The default is the latest.
# ISTACK_INSTALL_DIR picks the folder. The default is /usr/local/bin when you can write
# there, else ~/.local/bin.
set -eu

repo=https://github.com/irakli941/istack-cli

fail() {
  echo "install.sh: $*" >&2
  exit 1
}

# In a function, called on the last line, so a download cut short runs nothing.
main() {
  case $(uname -s) in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    *) fail "there is no build for $(uname -s). istack runs on macOS and Linux, and on Windows inside WSL." ;;
  esac
  case $(uname -m) in
    arm64 | aarch64) arch=arm64 ;;
    x86_64 | amd64) arch=amd64 ;;
    *) fail "there is no build for $(uname -m)." ;;
  esac

  # The latest release is looked up once, so the archive and its checksums come from the same one.
  version=${ISTACK_VERSION:-}
  if [ -z "$version" ]; then
    latest=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$repo/releases/latest") || fail "can't reach $repo/releases/latest"
    version=${latest##*/}
  fi
  case $version in
    v[0-9]*) ;;
    *) fail "can't find the release \"$version\". See $repo/releases" ;;
  esac
  archive=istack_${os}_${arch}.tar.gz
  url=$repo/releases/download/$version

  dir=${ISTACK_INSTALL_DIR:-}
  if [ -z "$dir" ]; then
    if [ -w /usr/local/bin ]; then dir=/usr/local/bin; else dir=$HOME/.local/bin; fi
  fi
  staged=$dir/.istack.$$

  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp" "$staged"' EXIT
  # Not every sh runs the EXIT trap when Ctrl-C stops it.
  trap 'exit 130' INT
  trap 'exit 143' TERM
  curl -fsSL -o "$tmp/$archive" "$url/$archive" || fail "can't download $url/$archive"
  curl -fsSL -o "$tmp/checksums.txt" "$url/checksums.txt" || fail "can't download $url/checksums.txt"

  want=$(awk -v file="$archive" '$2 == file { print $1 }' "$tmp/checksums.txt")
  if command -v sha256sum >/dev/null 2>&1; then
    got=$(sha256sum "$tmp/$archive" | cut -d ' ' -f 1)
  else
    got=$(shasum -a 256 "$tmp/$archive" | cut -d ' ' -f 1)
  fi
  if [ -z "$want" ] || [ "$want" != "$got" ]; then
    fail "$archive does not match the release's checksum. Nothing was installed."
  fi

  tar -xzf "$tmp/$archive" -C "$tmp" istack

  # Copied beside the old file and moved over it, so a run in progress keeps its program and a
  # copy cut short leaves the old one whole.
  mkdir -p "$dir"
  cp "$tmp/istack" "$staged"
  chmod 755 "$staged"
  mv -f "$staged" "$dir/istack"

  echo "istack $("$dir/istack" version) is installed in $dir"
  case ":$PATH:" in
    *":$dir:"*) ;;
    *) echo "$dir is not on your PATH. Add this line to your shell's profile: export PATH=\"$dir:\$PATH\"" ;;
  esac
}

main
