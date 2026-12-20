#!/usr/bin/env bash
# Usage: scripts/make-vhd.sh IN.img OUT.vhd
# Converts a raw image to the fixed-size VHD Azure takes for upload. Paths
# are relative to the current directory.
set -euo pipefail
in=${1:?usage: $0 IN.img OUT.vhd}
out=${2:?usage: $0 IN.img OUT.vhd}
size=$(stat -c %s "$in")
if ((size % 1048576 != 0)); then
  echo "make-vhd: $in is $size bytes, not a whole number of MiB" >&2
  exit 1
fi
rm -f "$out"
qemu-img convert -f raw -O vpc -o subformat=fixed,force_size=on "$in" "$out"
# Through bash: in Go's module cache this file has no executable bit.
bash "$(dirname "${BASH_SOURCE[0]}")/check-vhd.sh" "$out"
