#!/bin/sh
# fetch-rnnoise.sh — builds librnnoise from its source, which is not packaged
# by Homebrew and is BSD-3-Clause (see THIRD_PARTY_NOTICES.md).
#
# It clones a pinned tag into native/rnnoise/src, builds the library, and leaves
# native/rnnoise/librnnoise.dylib for scripts/stage-libs.sh to copy into
# resources/<os>-<arch>/.
#
# Set RNNOISE_TAG to build a different release. The tag is pinned so a build is
# reproducible; the version and its license are recorded in the notices file.
set -eu

cd "$(dirname "$0")/.."

RNNOISE_TAG=${RNNOISE_TAG:-v0.2}
DIR=native/rnnoise
SRC="$DIR/src"

if ! command -v git >/dev/null 2>&1; then
	echo "error: git is needed to fetch the rnnoise source" >&2
	exit 1
fi

mkdir -p "$DIR"
if [ ! -d "$SRC/.git" ]; then
	echo "cloning rnnoise $RNNOISE_TAG"
	git clone --depth 1 --branch "$RNNOISE_TAG" \
		https://gitlab.xiph.org/xiph/rnnoise.git "$SRC"
else
	echo "using existing $SRC"
fi

cd "$SRC"

# The v0.2 tag's vec_neon.h and vec.h include "os_support.h", which this tag's
# autotools build never generates (the header arrived in a later commit). Two
# macros it supplied are used, so the shim defines them; without it an arm64
# build fails on undeclared OPUS_CLEAR.
if [ ! -f src/os_support.h ]; then
	cat > src/os_support.h <<'SHIM'
#ifndef OS_SUPPORT_H
#define OS_SUPPORT_H
#include "opus_types.h"
#include <string.h>
#ifndef OPUS_INLINE
#  if defined(__GNUC__)
#    define OPUS_INLINE __inline__
#  else
#    define OPUS_INLINE inline
#  endif
#endif
#ifndef OPUS_CLEAR
#  define OPUS_CLEAR(a, n) (memset((a), 0, (n) * sizeof(*(a))))
#endif
#endif
SHIM
fi

# The model data is a separate download, and rnnoise's own download_model.sh
# reaches for wget, which a stock macOS does not have. Fetch it with curl, which
# every Mac has, and only when it is missing.
MODEL_VERSION=$(cat model_version)
MODEL_TAR="rnnoise_data-${MODEL_VERSION}.tar.gz"
if [ ! -f src/rnnoise_data.c ]; then
	if [ ! -f "$MODEL_TAR" ]; then
		echo "downloading the rnnoise model ${MODEL_VERSION}"
		curl -fsSL -o "$MODEL_TAR" \
			"https://media.xiph.org/rnnoise/models/${MODEL_TAR}"
	fi
	tar xvomf "$MODEL_TAR" >/dev/null
fi

# The build needs autotools, which a stock macOS has through Xcode's tools; the
# generated configure is in the tarball but not always the clone, so generate it
# when autogen.sh is there.
if [ ! -x ./configure ]; then
	if [ -x ./autogen.sh ]; then
		./autogen.sh
	else
		echo "error: no configure and no autogen.sh in $SRC" >&2
		exit 1
	fi
fi
./configure --disable-shared --enable-static --disable-examples --disable-doc >/dev/null
make -j"$(sysctl -n hw.ncpu 2>/dev/null || echo 4)" >/dev/null

# The static library has to be relinked into a dylib the app can load.
cd - >/dev/null
LIB="$SRC/.libs/librnnoise.a"
if [ ! -f "$LIB" ]; then
	echo "error: $LIB was not built" >&2
	exit 1
fi
# rnnoise depends on its own model data and, built static, needs the whole
# archive; -all_load pulls every object in.
clang -dynamiclib -o "$DIR/librnnoise.dylib" -Wl,-all_load "$LIB" \
	-install_name "@loader_path/librnnoise.dylib"
codesign -f -s - "$DIR/librnnoise.dylib" 2>/dev/null || true

echo "built $DIR/librnnoise.dylib"
echo "next: scripts/stage-libs.sh, then scripts/check-libs.sh"
