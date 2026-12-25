#!/bin/sh
# fetch-blackhole.sh — puts the official BlackHole 2ch driver into the app's
# resources, where the macOS "install" button copies it from.
#
# The driver is GPL-3.0 (see THIRD_PARTY_NOTICES.md), which is why bundling it is
# fine while VB-Cable (closed source) never is. It is fetched rather than
# committed because a driver bundle is binaries a source checkout should not
# carry.
#
# The official download is a signed .pkg, not a .zip: the pkg carries Apple's
# installer signature, so it is the version worth trusting. Extracting it with
# pkgutil gives the .driver bundle the app stages.
set -eu

cd "$(dirname "$0")/.."

VERSION=${BLACKHOLE_VERSION:-0.6.0}
ARCH=${1:-$(go env GOARCH)}
OUT="resources/darwin-${ARCH}"
WORK=build/blackhole-${VERSION}
PKG="$WORK/BlackHole2ch.v${VERSION}.pkg"
URL="https://existential.audio/downloads/BlackHole2ch.v${VERSION}.pkg"

mkdir -p "$WORK" "$OUT"

if [ ! -f "$PKG" ]; then
	echo "downloading BlackHole ${VERSION}"
	# -f fails on an HTTP error rather than saving an error page as a pkg.
	curl -fsSL -o "$PKG" "$URL"
fi

# --expand-full unpacks the whole tree, including a product archive's inner
# component package: the official download is a distribution pkg wrapping
# BlackHole.pkg, which a plain --expand leaves as an unopened archive.
EXTRACT="$WORK/root"
rm -rf "$EXTRACT" "$WORK/expanded"
mkdir -p "$EXTRACT"
echo "unpacking the pkg"
( cd "$EXTRACT" && pkgutil --expand-full "$OLDPWD/$PKG" payload ) || true

SRC=$(find "$EXTRACT" -name "BlackHole2ch.driver" -type d 2>/dev/null | head -1)
if [ ! -d "$SRC" ]; then
	echo "error: no BlackHole2ch.driver in $PKG" >&2
	exit 1
fi

rm -rf "$OUT/BlackHole2ch.driver"
cp -R "$SRC" "$OUT/BlackHole2ch.driver"
# The bundle keeps its own signature so Gatekeeper and coreaudiod accept it.
codesign --verify --deep --strict "$OUT/BlackHole2ch.driver" 2>/dev/null \
	&& echo "driver signature verified" \
	|| echo "warning: the driver bundle is not correctly signed; macOS may refuse to load it"

echo "staged $OUT/BlackHole2ch.driver"
shasum -a 256 "$PKG" | sed 's/^/pkg sha256: /'
