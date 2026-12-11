#!/bin/sh
# Run on Linux with UGREEN ugcli 1.1.0.31. An existing binary may be supplied
# using FOOD_SHELF_BINARY. With Go installed, the default is a clean build.
set -eu
if [ "$(uname -s)" != Linux ]; then
    echo "Build the installable UPK on Linux." >&2
    exit 1
fi
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
dest=${1:-"$root/dist"}
build_number=${BUILD_NUMBER:-4}
mkdir -p "$dest"
dest=$(cd "$dest" && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir -p "$stage/rootfs_amd64/bin" "$stage/rootfs_common/www"
cp "$root/package/project.yaml" "$stage/project.yaml"
cp "$root/brand/icon.png" "$stage/rootfs_common/icon.png"
for asset in index.html app.css app.js gateway.js icons.svg; do
    cp "$root/web/$asset" "$stage/rootfs_common/www/$asset"
done
exe="$stage/rootfs_amd64/bin/food-shelf"
if [ -n "${FOOD_SHELF_BINARY:-}" ]; then
    cp "$FOOD_SHELF_BINARY" "$exe"
else
    (cd "$root/backend" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GO111MODULE=off go build -trimpath -ldflags='-s -w' -o "$exe" .)
fi
# Ignore restrictive umasks on a developer workstation or CI runner.
chmod 0755 "$stage/rootfs_amd64" "$stage/rootfs_amd64/bin" "$exe" "$stage/rootfs_common" "$stage/rootfs_common/www"
chmod 0644 "$stage/project.yaml" "$stage/rootfs_common/icon.png" "$stage/rootfs_common/www/"*
cd "$stage"
"${UGCLI:-ugcli}" check
"${UGCLI:-ugcli}" pack --arch amd64 --product-series nasync --build "$build_number"
cp build_dir/pkgs/upk/*.upk "$dest/"
