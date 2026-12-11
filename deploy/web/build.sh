#!/bin/sh
# Run on a development machine with Docker and Go, or supply a static linux/amd64 FRESH_WEB_BINARY.
set -eu
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
root=$(CDPATH= cd -- "$here/../.." && pwd)
dest=${1:-"$root/dist"}
version=$(sed -n 's/^version: "\([0-9.]*\)"$/\1/p' "$root/package/project.yaml")
test -n "$version"
mkdir -p "$dest"
dest=$(cd "$dest" && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir "$stage/www"
if [ -n "${FRESH_WEB_BINARY:-}" ]; then
    cp "$FRESH_WEB_BINARY" "$stage/food-shelf"
else
    (cd "$root/backend" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GO111MODULE=off go build -trimpath -ldflags='-s -w' -o "$stage/food-shelf" .)
fi
cp "$here/Dockerfile" "$stage/Dockerfile"
for file in app.css app.js icons.svg index.html; do
    cp "$root/web/$file" "$stage/www/$file"
done
cp "$here/gateway.js" "$stage/www/gateway.js"
chmod 0755 "$stage/food-shelf" "$stage/www"
chmod 0644 "$stage/www/"*
docker build --platform linux/amd64 --tag "freshjournal:$version" "$stage"
docker image save --output "$stage/image.tar" "freshjournal:$version"
cp "$stage/image.tar" "$dest/freshjournal-$version-amd64.tar"
