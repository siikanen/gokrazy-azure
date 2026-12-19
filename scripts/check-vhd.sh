#!/usr/bin/env bash
# Usage: scripts/check-vhd.sh FILE
# Passes only for what Azure accepts as an uploaded disk: a fixed-size VHD
# whose virtual size is a whole number of MiB.
set -euo pipefail
f=${1:?usage: $0 FILE}
[[ -f $f ]] || { echo "check-vhd: FAIL, $f does not exist" >&2; exit 1; }

fsize=$(stat -c %s "$f")
cookie=$(tail -c 512 "$f" | head -c 8 | tr -d '\0')
if [[ $cookie != conectix ]]; then
  echo "check-vhd: FAIL, $f: footer cookie is '$cookie', want 'conectix' (not a VHD)" >&2
  exit 1
fi

# qemu-img probes a fixed VHD as raw, so name the format; it then reads the
# footer and reports the disk's own type and size.
info=$(qemu-img info -f vpc --output=json "$f")
format=$(jq -r .format <<<"$info")
vsize=$(jq -r '."virtual-size"' <<<"$info")

fail=()
[[ $format == vpc ]] || fail+=("format is $format, want vpc")
((vsize % 1048576 == 0)) || fail+=("virtual size $vsize is not a multiple of 1 MiB")
((fsize == vsize + 512)) || fail+=("file size $fsize != virtual size $vsize + 512 (not a fixed VHD)")

if ((${#fail[@]})); then
  echo "check-vhd: FAIL, $f:" >&2
  printf '  %s\n' "${fail[@]}" >&2
  exit 1
fi
echo "check-vhd: PASS, $f ($((vsize / 1048576)) MiB, fixed VHD)"
