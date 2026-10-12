#!/bin/sh
# Writes ./src, the module go.mod puts in place of github.com/pion/webrtc/v4: the pinned
# release with rtx-rtcp.patch applied. The patch makes an RTPSender also read RTCP sent to its
# RTX SSRC, which transport-wide feedback names when the last packet it covers was RTX.
set -eu

version=v4.2.6
sum=h1:e9H/du7PbYA2qMJkqKp9Ou2z5Igb/6qbKSeEeUCVv0M=

here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

info=$(cd "$work" && GOFLAGS= GOWORK=off go mod download -json "github.com/pion/webrtc/v4@$version")
dir=$(printf '%s\n' "$info" | sed -n 's/^[[:space:]]*"Dir": "\(.*\)",$/\1/p')
got=$(printf '%s\n' "$info" | sed -n 's/^[[:space:]]*"Sum": "\(.*\)",$/\1/p')
if [ "$got" != "$sum" ]; then
	echo "pion/webrtc $version has checksum $got, want $sum" >&2
	exit 1
fi

cp -R "$dir" "$work/src"
chmod -R u+w "$work/src"
(cd "$work/src" && git apply "$here/rtx-rtcp.patch")
rm -rf "$here/src"
mv "$work/src" "$here/src"
touch "$here/src/.patched"
