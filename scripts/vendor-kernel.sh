#!/usr/bin/env bash
# Fetches gokrazy/kernel.amd64's build inputs at the pinned commit and appends
# our Hyper-V block (kernel/hyperv.addendum.txt) to its config addendum.
# Always re-downloads first, so running it twice appends once.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
source versions.env

base=https://raw.githubusercontent.com/gokrazy/kernel.amd64/$KERNEL_AMD64_COMMIT
fetch() { curl -fsSL --retry 3 -o "$2" "$base/$1"; }

mkdir -p kernel/_build
fetch cmdline.txt kernel/cmdline.txt
# Raspberry Pi bootloader config. Unused on amd64, but the packer requires it.
fetch config.txt kernel/config.txt
for f in config.addendum.txt series upstream-url.txt 0001-gokrazy-logo.patch; do
  fetch "_build/$f" "kernel/_build/$f"
done
{ echo; cat kernel/hyperv.addendum.txt; } >> kernel/_build/config.addendum.txt
echo "vendored kernel.amd64 @ ${KERNEL_AMD64_COMMIT:0:12} ($(cat kernel/_build/upstream-url.txt))"
