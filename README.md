# gokrazy-azure

[gokrazy](https://gokrazy.org) on Azure.

gokrazy's stock amd64 kernel (`gokrazy/kernel.amd64`) has no Hyper-V drivers,
so it cannot see the disk or network of an Azure VM. This repository builds
that same kernel with the Hyper-V drivers added and packs a bare gokrazy
image as a VHD that Azure takes for upload. Local checks boot the image in
QEMU the way an Azure Generation 2 VM boots it, and it has booted once on a
real Azure VM. [docs/testing.md](docs/testing.md) has both.

The repository also has what an appliance built on this image needs on
Azure: the ready report, finding the data disk, and shipping logs to Azure
Monitor (see [Packages](#packages)).

## Build

The build needs Go, Docker (for the kernel build), QEMU with KVM, `jq`, Nix
(only to fetch the OVMF UEFI firmware) and [Task](https://taskfile.dev).

```sh
task test   # Go tests and the kernel config check, no build
task all    # kernel (about 5 minutes), image, boot checks
```

The steps one by one:

| Task | Does | Produces |
|---|---|---|
| `task kernel` | Fetches `kernel.amd64`'s build inputs at the pinned commit, adds our Hyper-V options, builds in Docker | `kernel/vmlinuz`, `kernel/lib/modules/` |
| `task image` | Packs the gok instance `gokrazy/hvdemo` and converts it to a fixed VHD | `out/hvdemo.img`, `out/hvdemo.vhd` |
| `task boot` | Boots the VHD in QEMU, once with the disk on SCSI and once on NVMe | `out/boot-scsi.log`, `out/boot-nvme.log` |
| `task ui` | Builds a local test image with gokrazy's web UI on, boots it and checks the UI answers | `out/hvdemo-ui.vhd`, `out/http-password.txt`, `out/boot-ui.log` |

`task ui` builds a test image for this machine only. Never upload it to
Azure. [docs/testing.md](docs/testing.md) says what each check proves and how
to look at the running image.

## Deploying to Azure

- Create the image definition as Generation 2.
- The image is not signed for Secure Boot. Azure creates new Gen2 VMs with
  Trusted Launch and Secure Boot on by default, and this image does not boot
  there: choose security type Standard, or turn Secure Boot off.
- Keep accelerated networking off: on sizes like `Dadsv5` it adds a Mellanox
  NIC, whose driver the kernel does not have (MANA, used by the newer sizes,
  is included but untested).
- The image can be used as specialized (or the disk attached directly),
  or as generalized, which needs the "ready" report: without it Azure
  reboots the VM after provisioning times out. `cmd/azureready` sends that
  report, but no Azure test has run with it yet, so specialized is the
  proven path.

Not done yet: the base image's `/perm` partition (left unformatted; the
build prints the `mkfs.ext4` command), NVMe data disks, and IPv6 (the image
has only gokrazy's DHCPv4 client, and the
[Azure test](docs/testing.md#azure-test-2026-12-13) was IPv4 only).

### The ready report (`cmd/azureready`)

At each boot, on an Azure VM only, `azureready` fetches the goal state from
Azure's WireServer (`168.63.129.16`) and posts the ready report Microsoft
documents for [images without a provisioning
agent](https://learn.microsoft.com/azure/virtual-machines/linux/no-agent).
It retries every 5 seconds until the network is up, then exits; it takes
nothing from Azure (no hostname, keys or custom data) and runs no
extensions or remote commands. It recognizes Azure by the DMI chassis asset
tag every Azure VM carries, as cloud-init does, and elsewhere exits at once.

Serial console lines to expect:

- `azureready: reported ready to Azure (incarnation N, attempt N, after Ns)`:
  also proves the VM got an address and a route.
- `azureready: attempt N failed, retrying every 5s: ...`: the first failure,
  then one a minute.
- `azureready: not an Azure VM, nothing to report`: the QEMU boot checks
  require this line, once.

## Packages

For images built on this one. They have no NetBird or other appliance
knowledge.

| Package | Does |
|---|---|
| `kernel` | The kernel package gok packs (`vmlinuz` and `lib/` are build outputs of `task kernel`) |
| `cmd/hvprobe` | Writes kernel, VMBus, disks and NICs to the kernel log, once per boot |
| `cmd/azureready` | Sends Azure the ready report at boot (above) |
| `cmd/logship` | Receives every service's syslog and sends it to Azure Monitor, as uid 2003 |
| `datadisk` | Finds the disk at SCSI LUN 0 on Azure's data disk controllers, checks it is blank, formats (ext4) and mounts it |
| `kmsg` | Writes lines to the kernel log, so they reach the serial console (Azure's boot diagnostics) |
| `logship` | Syslog parsing, the buffer, the IMDS token and the Logs Ingestion API client |
| `privdrop` | Starts a child process as an unprivileged uid, keeping only the capabilities asked for |
| `tools/fakemonitor` | Stands in for IMDS and the Logs Ingestion API in a QEMU boot check |

### The data disk (`datadisk`)

- The data disk is the disk at SCSI LUN 0 on one of Azure's data disk
  controllers (VMBus ids `{f8b3781b-…}`, `{f8b3781c-…}`, `{f8b3781d-…}`, from
  the udev rules in `Azure/azure-vm-utils`). `datadisk` finds it in sysfs,
  never by device name: on Azure `/dev/sdb` can be the temporary disk, which
  Azure wipes. Attach the data disk at LUN 0. On the 2026-12-14 Azure test of
  an image built on this one, it came up as `/dev/sdc` and was found.
- A disk is blank when its first MiB is all zero. Format only then; mount an
  ext4 disk as it is and leave any other disk alone.
- Formatting needs `mke2fs` in the image (for example from
  `github.com/gokrazy/mkfs`'s `third_party/e2fsprogs-*/mke2fs.amd64`, as an
  `ExtraFilePaths` entry).
- NVMe data disks (the v6 sizes that attach disks over NVMe) are not
  supported: there is no SCSI LUN 0. Use a SCSI size such as
  `Standard_D2ads_v5`.
- gokrazy services share init's mount namespace, so a disk mounted at `/perm`
  is visible to the whole system.

### Logs in Azure Monitor (`cmd/logship`)

gokrazy sends every service's stdout and stderr as syslog to the target in
`/etc/gokrazy/remote_syslog/target`. Point it at `127.0.0.1:5514`, where
`logship` listens. Started as root, `logship` opens `/dev/kmsg`, then runs
itself again as uid 2003 with no capabilities. Every 5 s it sends what it got
to the [Logs Ingestion
API](https://learn.microsoft.com/azure/azure-monitor/logs/logs-ingestion-api-overview),
with the columns `TimeGenerated` (when `logship` got the line), `Computer`,
`Service` (the gokrazy program name) and `Message`. It signs in with a token
from the VM's instance metadata service (IMDS) for the VM's managed
identity, so no secret is in the image.

Flags: `-endpoint` (the DCR's logs ingestion URL), `-dcr` (its immutable id),
`-stream` (its input stream, `Custom-<table>`), and `-client-id` when the VM
has more than one identity. Without `-endpoint` it says so and exits with
status 125, which gokrazy does not restart; leave the syslog target out of
such an image. For example, in the gok instance's `config.json`:

```json
"github.com/siikanen/gokrazy-azure/cmd/logship": {
  "CommandLineFlags": ["-endpoint=https://…", "-dcr=dcr-…", "-stream=Custom-MyApp_CL"],
  "ExtraFileContents": {"/etc/gokrazy/remote_syslog/target": "127.0.0.1:5514\n"}
}
```

On Azure it needs a Log Analytics workspace with a custom table of those four
columns, a DCR of `"kind": "Direct"` that maps the stream to it (Microsoft's
[Logs Ingestion API
tutorial](https://learn.microsoft.com/azure/azure-monitor/logs/tutorial-logs-ingestion-api)),
and a user-assigned identity on the VM with Monitoring Metrics Publisher
on that DCR and no other role: any process on the VM can get its token from
IMDS. Any process on the VM can also send to `127.0.0.1:5514`, so it can
forge or flood shipped lines.

Serial console lines:

- `logship: listening on 127.0.0.1:5514 (uid 2003)`: once per boot.
- `logship: no endpoint, not shipping`: built without `-endpoint`. A bad
  flag also exits with 125, after `logship: <error>`.
- `logship: first batch accepted (N records)`: once per boot, when Azure
  first takes a batch.
- `logship: <error>, retrying in Ns`: a batch was not sent. The wait is 1 s,
  then doubles up to 60 s, or longer if Azure asks with `Retry-After`. The
  line comes at most once a minute. `logship` starts before DHCP, so one
  `network is unreachable` line may appear early on each boot. A 403 means
  the identity has no role on the DCR yet.
- `logship: <error>, dropped N records`: Azure refused a batch for good (any
  other 4xx), for example a stream name the DCR does not know. Also at most
  once a minute.

Limits:

- Lines written before `logship` listens are lost: gokrazy sends them by UDP
  and nothing receives them.
- Lines still in `logship`'s buffer when the VM shuts down are lost: it does
  not flush on shutdown.
- `logship` does not wait for NTP, so the first records of a boot carry the
  VM's clock as it is then.
- The buffer holds 20000 lines. When it is full (Azure out of reach for a
  while), the oldest are dropped, and the next batch Azure takes starts with
  the record `logship: dropped N lines`.

To try `logship` in QEMU against `tools/fakemonitor`, see
[docs/testing.md](docs/testing.md#testing-logship-in-qemu).

## Building on this repository

An image of your own imports the packages from
`github.com/siikanen/gokrazy-azure` and uses its kernel package. The scripts
take paths relative to the current directory, so another repository can run
them on its own images:

- `scripts/make-vhd.sh IN.img OUT.vhd`: raw image to fixed VHD, checked.
- `scripts/boot-check.sh MODE VHD` with `BOOT_CHECK_HOOK=file`: the same
  QEMU boot and base checks (Hyper-V detected, VMBus devices, hvprobe and
  azureready lines), plus the hook's own disks, NIC and lines (see the
  script's header).

The kernel is a build output (`task kernel` in a checkout of this
repository), not committed, so build against a checkout.

## Layout

| Path | Purpose |
|---|---|
| `kernel/hyperv.addendum.txt` | Our Hyper-V options: the only kernel config we own |
| `kernel/_build/` | Upstream build inputs at the pin, with our options appended (generated by `scripts/vendor-kernel.sh`) |
| `kernel/` | The kernel package gok packs (`vmlinuz` and `lib/` are build outputs) |
| `gokrazy/hvdemo/config.json` | The gok instance |
| `cmd/`, `datadisk/`, `kmsg/`, `logship/`, `privdrop/` | See [Packages](#packages) |
| `tools/fakemonitor` | Stands in for IMDS and Azure Monitor in a QEMU boot check |
| `scripts/` | The build and check scripts |
| `docs/testing.md` | What the checks prove, and the Azure test |
| `versions.env` | Upstream pins |

## Updating

Change the commits in `versions.env`, then `task kernel` (it re-fetches the
upstream inputs and appends our block again) and `task image boot`.

`kernel/hyperv.addendum.txt` is the candidate for an issue on
`gokrazy/kernel.amd64`: its maintainer has said the generic kernel should run
on Hyper-V. Until that lands, this repository carries the build.
