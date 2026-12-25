#!/bin/sh
# stage-windows-libs.sh — builds the three Windows DLLs into
# resources/windows-amd64/, for a machine with mingw-w64.
#
# The Go side loads these with LoadLibrary through purego (GOAL §3.1: no cgo), so
# they must be PE DLLs whose imports are only what a clean Windows has:
# KERNEL32 and the UCRT, never the MSVC runtime or the MinGW ones
# (Spec 01 §4.3). Every link below passes -static-libgcc -static for that reason.
#
# Requirements:
#   brew install mingw-w64
#   an opus source tree (OPUS_SRC), which the script configures for the target
#
# Usage:
#   scripts/stage-windows-libs.sh [opus-source-dir]
set -eu

# The opus directory is resolved before the cd below, so a relative argument
# means what the caller's shell means by it, not what the repo root does.
OPUS_SRC=${1:-${OPUS_SRC:-}}
if [ -n "$OPUS_SRC" ]; then
	OPUS_SRC=$(cd "$OPUS_SRC" 2>/dev/null && pwd) || {
		echo "error: $1 is not a directory" >&2
		exit 1
	}
fi

cd "$(dirname "$0")/.."

OUT=resources/windows-amd64
mkdir -p "$OUT"

if ! command -v x86_64-w64-mingw32-gcc >/dev/null 2>&1; then
	if [ -d /opt/homebrew/opt/mingw-w64/bin ]; then
		PATH="/opt/homebrew/opt/mingw-w64/bin:$PATH"
		export PATH
	else
		echo "error: mingw-w64 is not installed (brew install mingw-w64)" >&2
		exit 1
	fi
fi

if [ -z "$OPUS_SRC" ] || [ ! -f "$OPUS_SRC/configure" ]; then
	echo "error: pass the opus source directory, or set OPUS_SRC" >&2
	exit 1
fi

WORK=build/windows-libs
mkdir -p "$WORK"

# ---- opus ------------------------------------------------------------------
# Static, then wrapped in a DLL with every object pulled in: -shared alone
# exports nothing from a static archive, which is how an earlier attempt produced
# a 4 KB DLL with no symbols.
if [ ! -f "$WORK/opus/.libs/libopus.a" ]; then
	echo "configuring opus for x86_64-w64-mingw32"
	rm -rf "$WORK/opus"
	cp -R "$OPUS_SRC" "$WORK/opus"
	( cd "$WORK/opus" && make distclean >/dev/null 2>&1 || true
	  ./configure --host=x86_64-w64-mingw32 --disable-shared --enable-static \
		--disable-doc --disable-extra-programs CFLAGS="-O2" >/dev/null
	  make -j"$(sysctl -n hw.ncpu 2>/dev/null || echo 4)" >/dev/null )
fi

echo "building opus.dll"
x86_64-w64-mingw32-gcc -shared -o "$OUT/opus.dll" \
	-Wl,--whole-archive "$WORK/opus/.libs/libopus.a" -Wl,--no-whole-archive \
	-static-libgcc -static -Wl,--kill-at

# ---- rnnoise ---------------------------------------------------------------
# The v0.2 tag's x86 path wants a celt_lpc_sse.h it does not ship, so the SSE
# macros are defined away and the generic path compiles instead: slower, correct.
ROOT=$(pwd)
RN="$ROOT/native/rnnoise/src"
if [ ! -d "$RN" ]; then
	echo "error: $RN is missing; run scripts/fetch-rnnoise.sh first" >&2
	exit 1
fi
echo "building rnnoise.dll"
( cd "$RN" && x86_64-w64-mingw32-gcc -shared -O2 -I include -I src \
	-UOPUS_X86_MAY_HAVE_SSE4_1 -UOPUS_X86_MAY_HAVE_SSE2 \
	-o "$ROOT/$OUT/rnnoise.dll" \
	src/denoise.c src/rnn.c src/pitch.c src/kiss_fft.c src/celt_lpc.c \
	src/nnet.c src/nnet_default.c src/parse_lpcnet_weights.c \
	src/rnnoise_data.c src/rnnoise_tables.c \
	-static-libgcc -static -Wl,--kill-at )

# ---- the Opus shim ---------------------------------------------------------
echo "building vmic_opus_wrap.dll"
x86_64-w64-mingw32-gcc -shared -O2 -DVMIC_AUDIO_BUILD \
	-I native/vmic_audio -I "$WORK/opus/include" \
	-o "$OUT/vmic_opus_wrap.dll" native/vmic_audio/opus_wrapper.c \
	"$WORK/opus/.libs/libopus.a" -static-libgcc -static -Wl,--kill-at

echo
echo "staged:"
ls -la "$OUT"
echo
echo "next: scripts/check-libs.sh"
