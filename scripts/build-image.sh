#!/usr/bin/env bash
# Usage: scripts/build-image.sh [ui]
# Builds out/hvdemo.img: the gok instance in gokrazy/hvdemo with our local
# kernel package, hvprobe and azureready. Run scripts/build-kernel.sh first.
#
# With `ui`, builds the local test image out/hvdemo-ui.img instead: the same
# instance with gokrazy's password-protected web UI turned on. The password
# is generated once into out/http-password.txt (git-ignored) and never
# committed. Do not upload that image: the UI also accepts updates, and on
# Azure it would answer on the VM's private address.
#
# The gok build directory points the local packages at this checkout with a
# replace directive, the way `gok add ./path` does. It is written here
# instead, because `gok add` would also list the kernel among the programs.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
source versions.env

variant=${1:-}
case $variant in ''|ui) ;; *) echo "usage: $0 [ui]" >&2; exit 2 ;; esac
size=2147483648 # 2 GiB, a whole number of MiB as Azure requires

[[ -s kernel/vmlinuz ]] || { echo "kernel/vmlinuz missing or empty; run scripts/build-kernel.sh" >&2; exit 1; }
mkdir -p out

parent=$PWD/gokrazy
instance=hvdemo
image=out/hvdemo.img
if [[ $variant == ui ]]; then
  # A copy of the instance, so the committed config keeps NoPassword.
  parent=$PWD/out/instances
  rm -rf "$parent/$instance"; mkdir -p "$parent"
  cp -r gokrazy/$instance "$parent/"
  pwfile=out/http-password.txt
  [[ -s $pwfile ]] || { (umask 077; head -c 18 /dev/urandom | base64 | tr -d '/+=\n' > "$pwfile"); }
  jq --rawfile pw "$pwfile" '.Update = {HTTPPassword: $pw}' \
    gokrazy/$instance/config.json > "$parent/$instance/config.json"
  image=out/hvdemo-ui.img
fi

builddir=$parent/$instance/builddir
# local_package IMPORTPATH MODULE DIR
local_package() {
  local d=$builddir/$1
  rm -rf "$d"; mkdir -p "$d"
  cat > "$d/go.mod" <<MOD
module gokrazy/build/$2

replace $2 => $PWD/$3

require $2 v0.0.0-00010101000000-000000000000
MOD
}
local_package github.com/siikanen/gokrazy-azure/kernel github.com/siikanen/gokrazy-azure/kernel kernel
local_package github.com/siikanen/gokrazy-azure/cmd/hvprobe github.com/siikanen/gokrazy-azure .
local_package github.com/siikanen/gokrazy-azure/cmd/azureready github.com/siikanen/gokrazy-azure .

GOBIN=$PWD/.superpowers/bin go install "github.com/gokrazy/tools/cmd/gok@$GOK_COMMIT"
.superpowers/bin/gok --parent_dir "$parent" -i "$instance" \
  overwrite --full "$image" --target_storage_bytes="$size"
