#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo 'Unsupported test host architecture' >&2; exit 1 ;;
esac
version=$(jq -r .version dist/metadata.json)
for image in debian:12-slim debian:13-slim rockylinux/rockylinux:9 rockylinux/rockylinux:10; do
  case "$image" in debian:*) format=deb ;; *) format=rpm ;; esac
  docker run --rm -v "$PWD/dist:/packages:ro" -v "$PWD/packaging:/tests:ro" \
    "$image" bash /tests/test-package.sh "/packages/filegate_linux_${arch}.${format}" "$version"
done

# Test a real package transition separately from the fresh-install suite.
previous=$(mktemp -d)
trap 'rm -f "$previous/filegate_linux_${arch}.deb" "$previous/filegate_linux_${arch}.rpm"
      rmdir "$previous"' EXIT
for format in deb rpm; do
  case "$arch.$format" in
    amd64.deb) digest=8910fe89bd679d1694b0eb9a8291adfeb09e12b6aa430e363a4f9a600d9ea65e ;;
    amd64.rpm) digest=896ba75d3dcb9aa1c73d797d76daaa6e8fcdc713d5bd2c489cd6c2c937673345 ;;
    arm64.deb) digest=49b657729bdb3bca56f75c782f63aa36f3062eeb75dbb1b6277c16bda5449c0c ;;
    arm64.rpm) digest=6473678efc241a9b3836215cc38f5748994a3609a747114212ee3801950600f1 ;;
  esac
  file="filegate_linux_${arch}.$format"
  curl -fsSL --retry 3 "https://github.com/k2b-dev/filegate/releases/download/v7.1.0/$file" -o "$previous/$file"
  echo "$digest  $previous/$file" | sha256sum --check
  case "$format" in deb) image=debian:13-slim ;; rpm) image=rockylinux/rockylinux:9 ;; esac
  docker run --rm -v "$previous:/previous:ro" -v "$PWD/dist:/packages:ro" -v "$PWD/packaging:/tests:ro" \
    "$image" bash /tests/test-upgrade.sh "/previous/$file" "/packages/$file" "$version"
done
