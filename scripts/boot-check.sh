#!/usr/bin/env bash
# Usage: scripts/boot-check.sh scsi|nvme|ui|kvm VHD, or MODE VHD with BOOT_CHECK_HOOK
# Boots a snapshot of VHD in QEMU the way an Azure Gen2 VM boots it (UEFI,
# Hyper-V CPU enlightenments) and waits for proof on the serial console.
#   scsi: OS disk on SCSI with a NIC, like most Azure sizes.
#   nvme: OS disk on NVMe and no NIC, like the newest sizes, and proves
#         hvprobe does not wait for the network.
#   ui:   as scsi, for the test image from `scripts/build-image.sh ui`. Also
#         requires gokrazy's web UI to answer on 127.0.0.1:$UI_PORT (default
#         8080) with the password in out/http-password.txt, which proves DHCP
#         and the network came up. With HOLD=1 the VM keeps running after the
#         check, so the UI can be opened in a browser; Ctrl-C stops it.
#   kvm:  as scsi, with hyperv=0: plain KVM, like Proxmox or another KVM host.
#   other modes need BOOT_CHECK_HOOK (below); they boot as scsi unless the
#         hook changes that.
# BOOT_CHECK_HOOK names a bash file this script sources, so an image built
# on this one can add its own checks to the same boot. It may define:
#   hook_setup: runs before QEMU starts, in this shell. It may change disk
#         and nic (QEMU arguments), set hyperv=0 (below), add lines to want (must appear), once
#         (must appear exactly once) and never (must not appear), add PIDs
#         of helper processes to pids (killed on exit), use $tmp (deleted on
#         exit), and extend summary (a grep -E pattern of lines to print on
#         success).
#   hook_check: runs on every poll; appends what is not there yet to missing.
# QEMU provides a VMBus with one Hyper-V balloon device on it, so the check
# requires hvprobe to count at least one VMBus device: only a kernel with our
# Hyper-V drivers finds it. QEMU has no Hyper-V synthetic disk or NIC, so
# whether those attach is left to the first Azure boot.
# hyperv is 1 unless the mode (kvm) or hook_setup sets it to 0. With 0, QEMU
# boots with -cpu host and no VMBus, 'Hypervisor detected: Microsoft Hyper-V'
# must not appear, and the VMBus device count is not checked.
# The serial log is kept at out/boot-<mode>.log.
# Paths are relative to the current directory, so another repository can
# run it on its own images.
set -euo pipefail

mode=${1:-}
vhd=${2:-}
if [[ -n ${BOOT_CHECK_HOOK:-} ]]; then
  # shellcheck source=/dev/null
  source "$BOOT_CHECK_HOOK"
  [[ $mode =~ ^[a-z0-9-]+$ ]] || { echo "usage: $0 MODE VHD" >&2; exit 2; }
else
  [[ $mode =~ ^(scsi|nvme|ui|kvm)$ ]] || { echo "usage: $0 scsi|nvme|ui|kvm VHD" >&2; exit 2; }
fi
[[ -f $vhd ]] || { echo "boot-check: FAIL, $vhd does not exist" >&2; exit 1; }
timeout_s=${BOOT_TIMEOUT:-120}
ui_port=${UI_PORT:-8080}
if [[ $mode == ui ]]; then
  pwfile=out/http-password.txt
  [[ -s $pwfile ]] || { echo "boot-check ui: FAIL, $pwfile missing; run scripts/build-image.sh ui" >&2; exit 1; }
  if ss -ltnH "sport = :$ui_port" | grep -q .; then
    echo "boot-check ui: FAIL, port $ui_port is in use; set UI_PORT" >&2; exit 1
  fi
fi
if [[ -z ${OVMF_CODE:-} ]]; then
  fd=$(nix build --no-link --print-out-paths nixpkgs#OVMF.fd)
  OVMF_CODE=$fd/FV/OVMF_CODE.fd
  OVMF_VARS=$fd/FV/OVMF_VARS.fd
fi
tmp=$(mktemp -d)
cp "${OVMF_VARS:?set OVMF_VARS with OVMF_CODE}" "$tmp/vars.fd"
chmod u+w "$tmp/vars.fd"

mkdir -p out
log=out/boot-$mode.log
: > "$log"

hyperv=1
case $mode in
  scsi) disk=(-device virtio-scsi-pci -device scsi-hd,drive=d0)
        nic=(-nic user,model=virtio-net-pci)
        want_block='hvprobe: block sda' ;;
  nvme) disk=(-device nvme,drive=d0,serial=hvdemo)
        nic=(-nic none)
        want_block='hvprobe: block nvme0n1' ;;
  ui)   disk=(-device virtio-scsi-pci -device scsi-hd,drive=d0)
        # Forwarded to localhost only. gokrazy serves the UI on the VM's
        # private address, which QEMU's DHCP sets to 10.0.2.15.
        nic=(-nic "user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:$ui_port-:80")
        want_block='hvprobe: block sda' ;;
  kvm)  disk=(-device virtio-scsi-pci -device scsi-hd,drive=d0)
        nic=(-nic user,model=virtio-net-pci)
        want_block='hvprobe: block sda'
        hyperv=0 ;;
  *)    disk=(-device virtio-scsi-pci -device scsi-hd,drive=d0)
        nic=(-nic user,model=virtio-net-pci)
        want_block='hvprobe: block sda' ;;
esac

want=(
  'Hypervisor detected: Microsoft Hyper-V'
  'hvprobe: kernel 7.3.8'
  "$want_block"
  'hvprobe: ready'
  # QEMU is not Azure: azureready must notice and exit for good (status 125).
  'azureready: not an Azure VM, nothing to report'
)
once=('hvprobe: ready' 'azureready: not an Azure VM')
never=()
pids=()
summary='hvprobe:|azureready:|logship:'
if declare -F hook_setup >/dev/null; then hook_setup; fi
if ((hyperv)); then
  cpu=host,kvm=off,hv-relaxed,hv-vapic,hv-time,hv-vpindex,hv-synic,hv-stimer,hv-runtime
  vmbus=(-device vmbus-bridge -device hv-balloon)
else
  cpu=host
  vmbus=()
  hv='Hypervisor detected: Microsoft Hyper-V'
  kept=()
  for w in "${want[@]}"; do [[ $w == "$hv" ]] || kept+=("$w"); done
  want=("${kept[@]}")
  never+=("$hv")
fi

qemu-system-x86_64 \
  -machine q35,accel=kvm -m 1024 -smp 2 \
  -cpu "$cpu" \
  -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
  -drive if=pflash,format=raw,file="$tmp/vars.fd" \
  -drive file="$vhd",format=vpc,if=none,id=d0,snapshot=on \
  "${vmbus[@]}" "${disk[@]}" "${nic[@]}" \
  -display none -monitor none -serial file:"$log" &
qemu=$!
trap 'kill $qemu "${pids[@]}" 2>/dev/null || true; wait $qemu "${pids[@]}" 2>/dev/null || true; rm -rf "$tmp"' EXIT

# Seconds, not iterations: the curl checks can make an iteration take longer.
SECONDS=0
while ((SECONDS < timeout_s)); do
  kill -0 $qemu 2>/dev/null || { echo "boot-check $mode: FAIL, QEMU exited" >&2; tail -40 "$log" >&2; exit 1; }
  missing=()
  for w in "${want[@]}"; do grep -qF -- "$w" "$log" || missing+=("$w"); done
  # Only a kernel with our Hyper-V drivers finds devices on QEMU's VMBus. The
  # lines above would also appear with gokrazy's stock kernel.
  if ((hyperv)); then
    grep -qE 'hvprobe: vmbus [1-9][0-9]* devices' "$log" || missing+=('hvprobe: vmbus N devices (N >= 1)')
  fi
  if declare -F hook_check >/dev/null; then hook_check; fi
  if [[ $mode == ui ]]; then
    # gokrazy's status page lists every service; hvprobe must be on it.
    page=$(curl -fsS -m 3 -u "gokrazy:$(cat "$pwfile")" "http://127.0.0.1:$ui_port/" 2>/dev/null || true)
    grep -qF '/user/hvprobe' <<<"$page" || missing+=("web UI on 127.0.0.1:$ui_port listing /user/hvprobe")
  fi
  for w in "${never[@]}"; do
    if grep -qF -- "$w" "$log"; then
      echo "boot-check $mode: FAIL, '$w' must not appear" >&2; tail -40 "$log" >&2; exit 1
    fi
  done
  if ((${#missing[@]} == 0)); then
    # hvprobe must stay up: a crash shows as gokrazy restarting it, which
    # prints its lines again.
    sleep 5
    for w in "${once[@]}"; do
      n=$(grep -cF "$w" "$log")
      if ((n != 1)); then
        echo "boot-check $mode: FAIL, '$w' seen $n times (restarted?)" >&2
        exit 1
      fi
    done
    for w in "${never[@]}"; do
      ! grep -qF -- "$w" "$log" || { echo "boot-check $mode: FAIL, '$w' must not appear" >&2; exit 1; }
    done
    echo "boot-check $mode: PASS after ${SECONDS}s"
    grep -E "$summary" "$log" | sed 's/^/  /'
    if [[ $mode == ui && ${HOLD:-} == 1 ]]; then
      echo "Web UI: http://127.0.0.1:$ui_port/  user gokrazy, password in $pwfile"
      echo "Serial log: $log. Ctrl-C stops the VM."
      wait $qemu || true
    fi
    exit 0
  fi
  sleep 1
done
echo "boot-check $mode: FAIL after ${timeout_s}s, not seen:" >&2
printf '  %s\n' "${missing[@]}" >&2
echo "--- last 40 lines of $log ---" >&2
tail -40 "$log" >&2
exit 1
