#!/usr/bin/env bash
# Usage: scripts/check-kernel.sh config|built
#   config: our Hyper-V block is in the vendored addendum, exactly once.
#   built:  the built kernel has every Hyper-V driver built in, and the
#           upstream drivers we rely on survived our append.
# Exits non-zero and lists what is missing on stderr.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

ours=kernel/hyperv.addendum.txt
vendored=kernel/_build/config.addendum.txt
marker='# --- gokrazy-azure: Hyper-V / Azure guest ---'
missing=()

case ${1:-} in
  config)
    [[ -f $vendored ]] || { echo "missing $vendored (run scripts/vendor-kernel.sh)" >&2; exit 1; }
    n=$(grep -cxF -- "$marker" "$vendored" || true)
    [[ $n == 1 ]] || missing+=("marker line found $n times, want 1")
    while read -r line; do
      [[ $line == CONFIG_* ]] || continue
      grep -qxF -- "$line" "$vendored" || missing+=("$line")
    done < "$ours"
    ;;
  built)
    [[ -s kernel/vmlinuz ]] || missing+=("kernel/vmlinuz (missing or empty)")
    shopt -s nullglob
    builtin=(kernel/lib/modules/*/modules.builtin)
    if ((${#builtin[@]} != 1)); then
      missing+=("exactly one kernel/lib/modules/*/modules.builtin (found ${#builtin[@]})")
    else
      for ko in \
        kernel/drivers/hv/hv_vmbus.ko \
        kernel/drivers/hv/hv_utils.ko \
        kernel/drivers/scsi/hv_storvsc.ko \
        kernel/drivers/net/hyperv/hv_netvsc.ko \
        kernel/drivers/pci/controller/pci-hyperv.ko \
        kernel/drivers/pci/controller/pci-hyperv-intf.ko \
        kernel/drivers/net/ethernet/microsoft/mana/mana.ko \
        kernel/drivers/ptp/ptp.ko \
        kernel/drivers/net/virtio_net.ko \
        kernel/drivers/nvme/host/nvme.ko; do
        grep -qxF -- "$ko" "${builtin[0]}" || missing+=("$ko")
      done
    fi
    ;;
  *) echo "usage: $0 config|built" >&2; exit 2 ;;
esac

if ((${#missing[@]})); then
  printf 'check-kernel %s: FAIL, missing:\n' "$1" >&2
  printf '  %s\n' "${missing[@]}" >&2
  exit 1
fi
echo "check-kernel $1: PASS"
