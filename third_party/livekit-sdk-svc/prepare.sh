#!/bin/sh
# Writes ./src, the module go.mod puts in place of github.com/livekit/server-sdk-go/v2: the
# pinned SVC fork with dependency-descriptor.patch applied. The patch adds WithDependencyDescriptor,
# which makes a publisher offer the dependency descriptor extension for video as Chromium does.
set -eu

module=github.com/ioqr/livekit-sdk-svc/v2
version=v2.16.2-0.20260415030250-d9cadcc76d4a
sum=h1:ftejtRCzG+yPyNat38zznJm5+wBCxluTBu66p3kzfEI=

here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

info=$(cd "$work" && GOFLAGS= GOWORK=off go mod download -json "$module@$version")
dir=$(printf '%s\n' "$info" | sed -n 's/^[[:space:]]*"Dir": "\(.*\)",$/\1/p')
got=$(printf '%s\n' "$info" | sed -n 's/^[[:space:]]*"Sum": "\(.*\)",$/\1/p')
if [ "$got" != "$sum" ]; then
	echo "$module $version has checksum $got, want $sum" >&2
	exit 1
fi

cp -R "$dir" "$work/src"
chmod -R u+w "$work/src"
(cd "$work/src" && git apply "$here/dependency-descriptor.patch")
rm -rf "$here/src"
mv "$work/src" "$here/src"
touch "$here/src/.patched"
