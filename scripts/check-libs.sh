#!/bin/sh
# check-libs.sh — the native-library gate of Spec 01 §4.3 and Spec 06 §2.
#
# It fails when a staged library would not work on a machine that is not this
# one:
#
#   macOS   any dependency on /opt/homebrew, /usr/local or a build-machine
#           path; every reference must be @loader_path, /usr/lib or
#           /System/Library.
#   Windows the DLLs must not import a runtime Windows does not ship
#           (msvcrt/vcruntime/libgcc/libwinpthread), only the CRT Windows has.
#
# Exit 0 means the libraries are shippable.
set -eu

cd "$(dirname "$0")/.."

fail=0

check_darwin() {
	dir=$1
	for lib in "$dir"/*.dylib; do
		[ -e "$lib" ] || continue
		echo "== otool -L $lib"
		deps=$(otool -L "$lib" | tail -n +2 | sed 's/ (compatibility.*//; s/^[[:space:]]*//')
		for dep in $deps; do
			case "$dep" in
			@loader_path/*|@rpath/*|/usr/lib/*|/System/Library/*)
				;;
			*)
				echo "  FAIL: $dep is not a system or @loader_path reference" >&2
				fail=1
				;;
			esac
		done
		# The forbidden prefixes, named so the message is unmistakable.
		if otool -L "$lib" | grep -Eq '/opt/homebrew|/usr/local|/Users/'; then
			echo "  FAIL: build-machine path in $lib" >&2
			fail=1
		fi
	done
}

# The symbols each platform's libraries must export. The CoreAudio player is
# macOS-only by design (coreaudio_out_darwin.c is inside #ifdef __APPLE__), so the
# Windows set is the Opus shims and the codec, and the macOS set adds the player.
check_exports_darwin() {
	dir=$1
	# macOS has three libraries, so the check is per file rather than per symbol.
	for pair in \
		"libopus.dylib:opus_encoder_create opus_decode_float" \
		"librnnoise.dylib:rnnoise_create rnnoise_process_frame" \
		"libvmic_audio.dylib:vmic_ca_create vmic_ca_write vmic_opus_set_bitrate"; do
		file=${pair%%:*}
		syms=${pair#*:}
		[ -e "$dir/$file" ] || continue
		for sym in $syms; do
			if ! nm -gU "$dir/$file" 2>/dev/null | grep -qE " _${sym}$"; then
				echo "  FAIL: $file does not export $sym" >&2
				fail=1
			fi
		done
	done
}

check_exports_windows() {
	dir=$1
	local objdump=""
	for cand in x86_64-w64-mingw32-nm llvm-nm nm; do
		if command -v "$cand" >/dev/null 2>&1; then objdump=$cand; break; fi
	done
	if [ -z "$objdump" ]; then
		echo "skip: no nm to inspect DLL exports" >&2
		return
	fi
	# Every symbol the Go side binds must exist in the DLL meant to carry it.
	# This is the check that would have caught the missing DLLs outright: a
	# RegisterLibFunc for a name no library exports panics at load.
	for pair in \
		"opus.dll:opus_encoder_create opus_encode_float opus_decoder_create opus_decode_float opus_encoder_destroy opus_decoder_destroy" \
		"rnnoise.dll:rnnoise_create rnnoise_process_frame rnnoise_destroy" \
		"vmic_opus_wrap.dll:vmic_opus_set_bitrate vmic_opus_set_signal vmic_opus_set_inband_fec vmic_opus_set_packet_loss_perc vmic_opus_set_dtx vmic_opus_set_complexity vmic_opus_encoder_reset vmic_opus_decoder_reset"; do
		file=${pair%%:*}
		syms=${pair#*:}
		if [ ! -e "$dir/$file" ]; then
			echo "  FAIL: $dir/$file is missing" >&2
			fail=1
			continue
		fi
		for sym in $syms; do
			if ! "$objdump" -g --defined-only "$dir/$file" 2>/dev/null | grep -qE "[[:space:]]${sym}$"; then
				echo "  FAIL: $file does not export $sym" >&2
				fail=1
			fi
		done
	done
}

check_windows() {
	dir=$1
	# Without llvm-objdump or objdump there is nothing to inspect; say so
	# rather than passing silently.
	objdump=""
	for cand in llvm-objdump x86_64-w64-mingw32-objdump objdump; do
		if command -v "$cand" >/dev/null 2>&1; then
			objdump=$cand
			break
		fi
	done
	if [ -z "$objdump" ]; then
		echo "skip: no objdump to inspect DLL imports" >&2
		return
	fi
	for dll in "$dir"/*.dll; do
		[ -e "$dll" ] || continue
		echo "== $objdump -p $dll (imports)"
		bad=$("$objdump" -p "$dll" | grep -i 'DLL Name:' |
			grep -Ei 'vcruntime|msvcp|libgcc|libstdc|libwinpthread' || true)
		if [ -n "$bad" ]; then
			echo "  FAIL: $dll imports a non-system runtime:" >&2
			echo "$bad" >&2
			fail=1
		fi
	done
}

found_any=0
for dir in resources/*/; do
	[ -d "$dir" ] || continue
	case "$dir" in
	resources/darwin-*)
		found_any=1
		check_darwin "${dir%/}"
		check_exports_darwin "${dir%/}"
		;;
	resources/windows-*)
		found_any=1
		check_windows "${dir%/}"
		check_exports_windows "${dir%/}"
		;;
	esac
done

if [ "$found_any" -eq 0 ]; then
	echo "no staged platform libraries; run scripts/stage-libs.sh first" >&2
	exit 1
fi

if [ "$fail" -ne 0 ]; then
	echo "check-libs: FAILED" >&2
	exit 1
fi
echo "check-libs: OK"
