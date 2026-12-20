# Testing

`task all` runs the local checks after the build. One boot on a real Azure VM
covered what QEMU cannot.

## What the local checks prove

- `scripts/check-kernel.sh built`: the Hyper-V bus, disk, network, utility,
  PCI and MANA drivers and the PTP clock driver (`CONFIG_PTP_1588_CLOCK`,
  which `hvclock` needs for the host's `hyperv` clock) are built into the
  kernel (not modules: gokrazy loads none by itself), and upstream's virtio
  and NVMe drivers are still there. Because it looks at the built kernel, it
  catches options the kernel's `olddefconfig` drops without an error.
- `scripts/check-kernel.sh config`: every option of our Hyper-V block, PTP
  included, is in the vendored config text, and the block is there exactly
  once. It checks the text only, before any build.
- `scripts/check-vhd.sh`: the VHD is fixed-size with a whole number of MiB,
  as Azure requires for upload.
- `scripts/boot-check.sh`: under UEFI firmware (Gen2 has no BIOS) and with
  Hyper-V CPU enlightenments, the kernel reports
  `Hypervisor detected: Microsoft Hyper-V`, negotiates with QEMU's VMBus
  (`hv_vmbus: Vmbus version`) and finds the Hyper-V balloon device on it
  (`hvprobe: vmbus 1 devices`), which gokrazy's stock kernel cannot. It finds
  its root file system by PARTUUID on SCSI and on NVMe, and `hvprobe` reports
  once and stays up, also with no network. In `ui` mode it also fetches the
  web UI's status page through the network card, which proves DHCP worked.
  In `kvm` mode it boots without Hyper-V emulation (`-cpu host`, no VMBus),
  as on Proxmox or another KVM host: the kernel must not report Hyper-V, and
  `hvprobe` must still reach `hvprobe: ready` once.

### What they cannot show

QEMU has no Hyper-V synthetic disk (storvsc) or NIC (netvsc), so the local
checks cannot show Azure's disk and NIC attach. The [Azure
test](#azure-test-2026-12-13) did.

The NVMe run proves only that the root file system is found by PARTUUID. On
Azure, NVMe disks sit behind Hyper-V's virtual PCI (`pci-hyperv`), which QEMU
does not provide, and no Azure test has covered an NVMe size yet.

## Looking at the running image

The Azure image (`out/hvdemo.vhd`) has no network access: with
`Update.NoPassword` gokrazy serves its web UI only on a socket inside the VM.
To see it, build the separate test image and keep it running:

```sh
HOLD=1 task ui
```

Then open <http://127.0.0.1:8080/> (user `gokrazy`, password in
`out/http-password.txt`). It lists the services, their logs and the
kernel log. QEMU forwards the port to localhost only; `UI_PORT` picks another.

The test image is for this machine only. Its UI also accepts updates, so
never upload it to Azure, where it would answer on the VM's private address.
Don't build it in CI either: gok prints the URL with the password in it.

## Testing `logship` in QEMU

Run `tools/fakemonitor` on the host and pass `logship`
`-endpoint=http://10.0.2.2:PORT -dcr=dcr-test -imds-url=http://10.0.2.2:PORT`
with any `-stream`. `fakemonitor` hands out a fake token and writes every
record it gets to `-out` as JSON lines.

## Azure test (2026-12-13)

`out/hvdemo.vhd` (the image without the web UI) booted on a real Azure VM.

### Setup

Resource group `rg-nb-dev`, North Europe, `Standard_D2ads_v5`,
Generation 2, security type Standard (Secure Boot off), accelerated
networking off, no public IP, a network security group with no inbound
rules, boot diagnostics on with managed storage. The VM was created from the
uploaded disk directly (`--attach-os-disk`), which makes it specialized:
Azure expects no "ready" report from it. The resources were deleted after
the test.

```sh
az disk create -g RG -n DISK --upload-type Upload \
  --upload-size-bytes "$(stat -c %s out/hvdemo.vhd)" --sku Standard_LRS \
  --os-type Linux --hyper-v-generation V2
SAS=$(az disk grant-access -g RG -n DISK --access-level Write \
  --duration-in-seconds 3600 --query accessSAS -o tsv)   # accessSAS, not accessSas
azcopy copy out/hvdemo.vhd "$SAS" --blob-type PageBlob
az disk revoke-access -g RG -n DISK
az vm create -g RG -n VM --attach-os-disk DISK --os-type linux \
  --size Standard_D2ads_v5 --security-type Standard \
  --vnet-name VNET --subnet default --nsg "" --public-ip-address "" \
  --accelerated-networking false
az vm boot-diagnostics enable -g RG -n VM   # then restart, to log a whole boot
az vm boot-diagnostics get-boot-log -g RG -n VM | jq -r .
```

### Results

From the serial log:

- Firmware `Hyper-V UEFI Release v4.1`, `Secure boot disabled`,
  `Hypervisor detected: Microsoft Hyper-V`, `hv_vmbus: Vmbus version:5.3`.
- Disk: `hv_storvsc` attached both Azure disks (`Msft Virtual Disk`): `sda`,
  the OS disk, and `sdb`, the VM's temporary disk. The root file system
  mounted from `sda2` by PARTUUID.
- Network: `hv_netvsc` registered and `hvprobe` reported `net eth0 lo`.
- `hv_utils` loaded heartbeat, shutdown and time sync, so the portal can see
  the VM is alive and shut it down cleanly.
- `hvprobe: vmbus 12 devices`, then `hvprobe: ready` once and no restarts.
  The VM stayed at "Provisioning succeeded" and running.

`hvprobe` also prints `hvprobe: ptp <names>`, the name of every PTP clock;
`hvclock` follows the one named `hyperv`. This test predates that line. An
appliance built on this image printed `hvprobe: ptp hyperv` on an Azure VM on
2026-12-19. In QEMU the line shows whatever QEMU offers, or `none`.

The log does not show whether `eth0` got an address. gokrazy's DHCP client
does not log to the serial console, and without an Azure agent Azure does not
show the guest's address.

Two other things showed up: `randomd` cannot save its seed because `/perm` is
not formatted, and the upstream kernel argument `rootdelay=10` costs about 10
seconds per boot.
