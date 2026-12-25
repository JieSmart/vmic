#!/bin/sh
# stage-libs.sh — builds libvmic_audio and puts it, and libopus, where the app
# loads them from: resources/<goos>-<goarch>/.
#
# It builds with CMake when that is installed, and with clang directly when it
# is not (a fresh macOS has clang, not necessarily cmake), so the step works on
# any developer machine. Both paths produce the same library.
#
# Usage:
#   scripts/stage-libs.sh                 # the running platform and arch
#   scripts/stage-libs.sh darwin amd64    # another target (needs its toolchain)
#
# The dylib is linked against the OPUS_PREFIX you name, so a release should set
# it to a static libopus (see native/vmic_audio/CMakeLists.txt and README).
set -eu

cd "$(dirname "$0")/.."

GOOS=${1:-$(go env GOOS)}
GOARCH=${2:-$(go env GOARCH)}
OUT="resources/${GOOS}-${GOARCH}"
STAMP=$(date +%Y%m%d-%H%M%S)

echo "staging libvmic_audio for ${GOOS}/${GOARCH} into ${OUT}"
mkdir -p "$OUT"
# A file staged earlier is read-only (a signed library keeps its mode), and cp
# would refuse to overwrite it: clear the mode before copying.
for f in "$OUT"/*.dylib; do
	[ -e "$f" ] && chmod u+w "$f"
done

# ---- build ----------------------------------------------------------------

if command -v cmake >/dev/null 2>&1 && [ "$GOOS" = "$(go env GOOS)" ] && [ "$GOARCH" = "$(go env GOARCH)" ]; then
	echo "building with cmake"
	BUILD_DIR="native/vmic_audio/build-${GOOS}-${GOARCH}"
	cmake -S native/vmic_audio -B "$BUILD_DIR" -DCMAKE_BUILD_TYPE=Release \
		${OPUS_PREFIX:+-DOPUS_PREFIX="$OPUS_PREFIX"} >/dev/null
	cmake --build "$BUILD_DIR" >/dev/null
	PRODUCT="$BUILD_DIR/libvmic_audio.dylib"
else
	echo "building with clang directly"
	OPUS_PREFIX=${OPUS_PREFIX:-/opt/homebrew}
	# opus is keg-only in Homebrew: its files are under opt/opus, not the
	# prefix, and opus.h lives one level down in include/opus.
	OPUS_INC=""
	for cand in "$OPUS_PREFIX/include" "$OPUS_PREFIX/include/opus" \
		"$OPUS_PREFIX/opt/opus/include" "$OPUS_PREFIX/opt/opus/include/opus"; do
		if [ -f "$cand/opus.h" ]; then OPUS_INC=$cand; break; fi
	done
	if [ -z "$OPUS_INC" ]; then
		echo "error: opus.h not found under $OPUS_PREFIX; install opus or set OPUS_PREFIX" >&2
		exit 1
	fi
	OPUS_LIB=""
	for cand in "$OPUS_PREFIX/lib/libopus.a" "$OPUS_PREFIX/opt/opus/lib/libopus.a"; do
		if [ -f "$cand" ]; then OPUS_LIB=$cand; break; fi
	done
	if [ -z "$OPUS_LIB" ]; then
		for cand in "$OPUS_PREFIX/lib/libopus.dylib" "$OPUS_PREFIX/opt/opus/lib/libopus.dylib"; do
			if [ -f "$cand" ]; then OPUS_LIB=$cand; break; fi
		done
	fi
	if [ -z "$OPUS_LIB" ]; then
		echo "error: libopus not found under $OPUS_PREFIX" >&2
		exit 1
	fi
	# -bundle-style single library: the Opus shims plus the CoreAudio player.
	PRODUCT="native/vmic_audio/build-${GOOS}-${GOARCH}/libvmic_audio.dylib"
	mkdir -p "$(dirname "$PRODUCT")"
	SRC="native/vmic_audio/opus_wrapper.c"
	if [ "$GOOS" = "darwin" ]; then
		SRC="$SRC native/vmic_audio/coreaudio_out_darwin.c"
	fi
	# shellcheck disable=SC2086
	clang -std=c11 -O2 -fPIC -fvisibility=hidden -DVMIC_AUDIO_BUILD \
		-I native/vmic_audio -I "$OPUS_INC" \
		-install_name "@loader_path/libvmic_audio.dylib" \
		-framework AudioToolbox -framework AudioUnit -framework CoreAudio \
		-framework CoreFoundation \
		-shared -o "$PRODUCT" $SRC "$OPUS_LIB"
fi

# ---- stage ----------------------------------------------------------------

cp "$PRODUCT" "$OUT/libvmic_audio.dylib"

# libopus, next to it, from the same prefix. A static libopus is already inside
# libvmic_audio and needs no copy; a dynamic one is copied and its install name
# rewritten to @loader_path so no /opt/homebrew path survives.
OPUS_PREFIX=${OPUS_PREFIX:-/opt/homebrew}
OPUS_DYLIB=""
for cand in "$OPUS_PREFIX/lib/libopus.dylib" "$OPUS_PREFIX/opt/opus/lib/libopus.dylib"; do
	if [ -f "$cand" ]; then OPUS_DYLIB=$cand; break; fi
done
if [ -n "$OPUS_DYLIB" ]; then
	cp "$OPUS_DYLIB" "$OUT/libopus.dylib"
	install_name_tool -id "@loader_path/libopus.dylib" "$OUT/libopus.dylib"
	install_name_tool -change "$OPUS_DYLIB" \
		"@loader_path/libopus.dylib" "$OUT/libvmic_audio.dylib" 2>/dev/null || true
fi

# Re-sign ad hoc after any edit. install_name_tool invalidates the embedded
# signature, and macOS then kills any process that dlopens the library rather
# than reporting an error, which reads as a mysterious "signal: killed".
if [ "$(uname -s)" = "Darwin" ] && command -v codesign >/dev/null 2>&1; then
	for sig in "$OUT"/*.dylib; do
		[ -e "$sig" ] || continue
		codesign -f -s - "$sig" >/dev/null 2>&1 || {
			echo "error: codesign failed for $sig" >&2
			exit 1
		}
	done
fi

# librnnoise, when it has been built (scripts/fetch-rnnoise.sh).
if [ -f "native/rnnoise/librnnoise.dylib" ]; then
	cp "native/rnnoise/librnnoise.dylib" "$OUT/librnnoise.dylib"
fi

echo "staged:"
ls -la "$OUT"
echo
echo "next: scripts/check-libs.sh ${GOOS} ${GOARCH}"
echo "build stamp: $STAMP"
