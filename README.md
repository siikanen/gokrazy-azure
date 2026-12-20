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

The built kernel is committed (`kernel/vmlinuz`, `kernel/lib/`), so `task image`
and `task boot` work on a fresh clone. `task all` and `task kernel` build it
again, which replaces the committed files.

The steps one by one:

| Task | Does | Produces |
|---|---|---|
| `task kernel` | Fetches `kernel.amd64`'s build inputs at the pinned commit, adds our Hyper-V options, builds in Docker | `kernel/vmlinuz`, `kernel/lib/modules/` |
| `task image` | Packs the gok instance `gokrazy/hvdemo` and converts it to a fixed VHD | `out/hvdemo.img`, `out/hvdemo.vhd` |
| `task boot` | Boots the VHD in QEMU with the disk on SCSI, on NVMe, and on SCSI under plain KVM | `out/boot-scsi.log`, `out/boot-nvme.log`, `out/boot-kvm.log` |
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
| `kernel` | The kernel package gok packs, a Go module of its own (`vmlinuz` and `lib/` are built by `task kernel` and committed) |
| `cmd/hvprobe` | Writes kernel, VMBus, disks and NICs to the kernel log, once per boot |
| `cmd/azureready` | Sends Azure the ready report at boot (above) |
| `cmd/logship` | Receives every service's syslog and sends it to Azure Monitor, as uid 2003 |
| `datadisk` | Finds the disk at SCSI LUN 0 on Azure's data disk controllers, checks it is blank, formats (ext4) and mounts it |
| `hvclock` | Reads the Azure host's clock from the `hyperv` PTP device and keeps the system clock on it |
| `imds` | Gets managed identity tokens from IMDS, for Azure Monitor or Key Vault |
| `keyvault` | A `crypto.Signer` over an EC key that stays in Azure Key Vault, and creating such keys |
| `keyvault/kvfake` | Stands in for IMDS and Key Vault in tests: a small vault of keys, key versions and secrets, and the VM's user data |
| `kmsg` | Writes lines to the kernel log, so they reach the serial console (Azure's boot diagnostics) |
| `logship` | Syslog parsing, the buffer and the Logs Ingestion API client |
| `privdrop` | Starts a child process as an unprivileged uid, keeping only the capabilities asked for |
| `tools/fakemonitor` | Stands in for IMDS and the Logs Ingestion API in a QEMU boot check |
| `tools/fakevault` | Serves `keyvault/kvfake` for a QEMU boot check, keeping its keys and secrets in a state file |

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

### Host clock (`hvclock`)

An appliance on Azure has no network time source. Azure gives the guest the
host's time instead, as Microsoft describes in [Time sync for Linux VMs in
Azure](https://learn.microsoft.com/azure/virtual-machines/linux/time-sync):
the `hv_utils` driver exposes it as a read-only PTP clock named `hyperv`.
`hvclock.Find` locates that device in sysfs, `Open` and `Clock.Now` read it,
and `Keeper` corrects the system clock every 5 s: an offset of 500 ms or more
is stepped, 1 ms up to 500 ms is slewed, less is left alone. When the host's
last sample is over 10 minutes old the kernel answers `ESTALE`, which is
`ErrStale`; nothing is changed then. Before the host's first sample arrives
the clock reads a date in 2185 with no error, so a time before 2025 or in
2100 or later is `ErrImplausible`, and nothing is changed either. `Keeper.Run`
logs `host clock: <error>` when the host's clock cannot be read and
`system clock: <error>` when `clock_settime` or `adjtimex` fails, together at
most once a minute. Setting the clock needs `CAP_SYS_TIME`. Only 64-bit Linux
is supported.

Not yet run on an Azure VM: only the device lookup and the correction logic
are tested, with fakes.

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
has more than one identity. Without `-endpoint`, once it runs as uid 2003 it
reads the VM's user data (retrying every 5 s) and takes the endpoint and DCR
from its `logs` object, and the client id from `identity_client_id` when
`-client-id` is not given:

```json
{"identity_client_id": "…", "logs": {"endpoint": "https://…", "dcr": "dcr-…"}}
```

Other keys are ignored. With no endpoint from either, it says so and exits
with status 125, which gokrazy does not restart. For example, in the gok
instance's `config.json`:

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
- `logship: no endpoint and not on Azure, not shipping`: no `-endpoint`
  and no user data to read, before dropping privileges.
- `logship: no endpoint, not shipping`: no `-endpoint` and no `logs` in the
  user data.
- `logship: user data: <error>`: the user data could not be read yet; at
  most once a minute while it retries.
- `logship: user data: <error>, not shipping`: the user data is not a JSON
  object, or its `logs` has an endpoint that is not `https://` or no `dcr`.
- `logship: logs in user data need -stream`: the image gives no `-stream`.
- These lines but the retrying one end with exit status 125, as does a bad
  flag, after `logship: <error>`.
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

### Key Vault signer (`keyvault`)

`Client.Signer` reads a key's public half once and returns a
`crypto.Signer` that signs through Key Vault's REST API (version 7.4), so
the private key never leaves the vault. It works with `crypto/x509` and
anything else that takes a `crypto.Signer`. Only EC keys on P-256, P-384 or
P-521 are supported, and the key version must be given: a signer never
follows a key to a newer version. Each signature is checked against the
public key before it is returned. `Client.CreateECKey` creates a
non-exportable HSM key (`EC-HSM`) for signing.

This package has been tested against `keyvault/kvfake` only and has not yet
been run against Azure Key Vault: the create request's body, the roles named
below and access over a private endpoint are untested.

Tokens come from `imds.TokenSource` with `imds.ResourceKeyVault` on a VM,
or `keyvault.StaticToken` for a token from
`az account get-access-token --resource https://vault.azure.net`. The
identity needs the **Key Vault Crypto User** role on the key to sign (and
**Key Vault Crypto Officer** to create keys). A 401 gets a fresh token and
one more try; 429 and 5xx are retried 4 times (1, 2, 4, 8 s, or what
`Retry-After` says); anything else fails at once. One `Sign` takes at most
`Client.SignTimeout` (60 s by default), retries included: when a wait would
go past it, `Sign` fails at once instead of waiting. Any `Sign` error is safe
to retry later.

In QEMU, run `tools/fakevault -state FILE [-user-data UDFILE]` on the host
(port 18444) and point both the IMDS URL and the vault URL at
`http://10.0.2.2:18444`. It starts with an empty vault when `FILE` is
missing, and rewrites `FILE` (mode 0600) whenever a key is created or a
secret written, so a second run finds what the first one made. Versions of a
key are `fake0001`, `fake0002`, … in creation order; a key or secret it does
not hold answers 404. It answers the token `fake-token`, serves the bytes of
`UDFILE` as the VM's user data, and like the real services it refuses a
token request for another resource and a Key Vault request with an
`api-version` other than 7.4.

## Building on this repository

An image of your own imports the packages from
`github.com/siikanen/gokrazy-azure` and uses its kernel package. The scripts
take paths relative to the current directory, so another repository can run
them on its own images:

- `scripts/make-vhd.sh IN.img OUT.vhd`: raw image to fixed VHD, checked.
- `scripts/boot-check.sh MODE VHD` with `BOOT_CHECK_HOOK=file`: the same
  QEMU boot and base checks (Hyper-V detected, VMBus devices, hvprobe and
  azureready lines), plus the hook's own disks, NIC and lines (see the
  script's header). A hook that sets `hyperv=0` in `hook_setup` boots under
  plain KVM, as `kvm` mode does: no Hyper-V and no VMBus check.

The built kernel is committed, so another repository can depend on this one
through Go modules instead of a checkout next to it. There are two modules,
tagged together:

| Module | Tag | Holds |
|---|---|---|
| `github.com/siikanen/gokrazy-azure` | `vX.Y.Z` | The packages, the tools and the scripts |
| `github.com/siikanen/gokrazy-azure/kernel` | `kernel/vX.Y.Z` | The kernel package: `vmlinuz`, `lib/`, `cmdline.txt` |

The repository is private, so Go must fetch it from GitHub directly: set
`GOPRIVATE=github.com/siikanen/*` and give git credentials for GitHub.

`go list -m -f '{{.Dir}}' github.com/siikanen/gokrazy-azure` prints where Go
keeps the module. Files there are read-only and have lost their executable
bit, so run the scripts from there with `bash`, for example
`bash "$dir/scripts/make-vhd.sh" IN.img OUT.vhd`.

## Layout

| Path | Purpose |
|---|---|
| `kernel/hyperv.addendum.txt` | Our Hyper-V options: the only kernel config we own |
| `kernel/_build/` | Upstream build inputs at the pin, with our options appended (generated by `scripts/vendor-kernel.sh`) |
| `kernel/` | The kernel package gok packs (`vmlinuz` and `lib/` are built by `task kernel` and committed) |
| `gokrazy/hvdemo/config.json` | The gok instance |
| `cmd/`, `datadisk/`, `hvclock/`, `imds/`, `keyvault/`, `kmsg/`, `logship/`, `privdrop/` | See [Packages](#packages) |
| `tools/fakemonitor` | Stands in for IMDS and Azure Monitor in a QEMU boot check |
| `tools/fakevault` | Stands in for IMDS (tokens and user data) and Azure Key Vault in a QEMU boot check |
| `scripts/` | The build and check scripts |
| `docs/testing.md` | What the checks prove, and the Azure test |
| `versions.env` | Upstream pins |

## Updating

Change the commits in `versions.env`, then `task kernel` (it re-fetches the
upstream inputs and appends our block again) and `task image boot`. Commit
the new `kernel/vmlinuz` and `kernel/lib/`, then tag both modules on that
commit (`vX.Y.Z` and `kernel/vX.Y.Z`).

`kernel/hyperv.addendum.txt` is the candidate for an issue on
`gokrazy/kernel.amd64`: its maintainer has said the generic kernel should run
on Hyper-V. Until that lands, this repository carries the build.
