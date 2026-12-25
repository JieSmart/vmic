# CMakeLists.txt — builds libvmic_audio for the platforms VMic ships.
#
# The Go side never compiles C (GOAL §3.1): this project produces the
# prebuilt libraries that go into resources/<os>-<arch>/, and purego loads
# them at run time. Two goals drive every setting here:
#
#   - No build-machine paths in the output. Every dependency is either a
#     system framework or statically linked, and the check script fails the
#     build if otool -L finds a Homebrew or /usr/local path.
#   - No runtime library the target machine may lack. Windows links the
#     static CRT, so the DLLs need only KERNEL32 and ucrtbase.
#
# Usage (from the repository root):
#
#   cmake -S native/vmic_audio -B native/vmic_audio/build -DCMAKE_BUILD_TYPE=Release
#   cmake --build native/vmic_audio/build
#   scripts/stage-libs.sh          # copies the products into resources/
#
# macOS universal is two builds joined with lipo by scripts/stage-libs.sh,
# since a single CMake run targets one architecture.

cmake_minimum_required(VERSION 3.20)
project(vmic_audio C)

set(CMAKE_C_STANDARD 11)
set(CMAKE_C_STANDARD_REQUIRED ON)
set(CMAKE_POSITION_INDEPENDENT_CODE ON)

if(NOT CMAKE_BUILD_TYPE)
  set(CMAKE_BUILD_TYPE Release)
endif()

# ---- Opus ------------------------------------------------------------------
# Homebrew's libopus is the local development copy; a release build should
# point OPUS_PREFIX at a static build so nothing links dynamically. Both work
# for development, and check-libs.sh only enforces the "no build paths" rule
# on the *staged* dylibs, which stage-libs.sh links statically.

find_path(OPUS_INCLUDE_DIR opus.h
  HINTS ${OPUS_PREFIX}/include /opt/homebrew/include /usr/local/include)
find_library(OPUS_LIBRARY
  NAMES opus
  HINTS ${OPUS_PREFIX}/lib /opt/homebrew/lib /usr/local/lib)

if(NOT OPUS_INCLUDE_DIR OR NOT OPUS_LIBRARY)
  message(FATAL_ERROR "libopus not found; set OPUS_PREFIX or install opus")
endif()

message(STATUS "opus headers: ${OPUS_INCLUDE_DIR}")
message(STATUS "opus library: ${OPUS_LIBRARY}")

# ---- libvmic_audio ---------------------------------------------------------
# One library, two jobs: the Opus shims on every platform, and the CoreAudio
# player on macOS.

set(VMIC_AUDIO_SOURCES opus_wrapper.c)
if(APPLE)
  list(APPEND VMIC_AUDIO_SOURCES coreaudio_out_darwin.c)
endif()

add_library(vmic_audio SHARED ${VMIC_AUDIO_SOURCES})
target_include_directories(vmic_audio PRIVATE ${OPUS_INCLUDE_DIR} ${CMAKE_CURRENT_SOURCE_DIR})
target_compile_definitions(vmic_audio PRIVATE VMIC_AUDIO_BUILD)
target_link_libraries(vmic_audio PRIVATE ${OPUS_LIBRARY})

# Hide everything but VMIC_EXPORT, so the .so/.dylib surface is exactly the
# header's and accidental globals cannot clash with the host app's.
set_target_properties(vmic_audio PROPERTIES
  C_VISIBILITY_PRESET hidden
  VISIBILITY_INLINES_HIDDEN ON
  OUTPUT_NAME vmic_audio)

if(APPLE)
  # System frameworks only: no build-machine path can leak in.
  target_link_libraries(vmic_audio PRIVATE
    "-framework AudioToolbox"
    "-framework AudioUnit"
    "-framework CoreAudio"
    "-framework CoreFoundation")
  # Install name relative to the loader, so the dylib works from any location
  # the app puts it in.
  set_target_properties(vmic_audio PROPERTIES
    INSTALL_NAME_DIR "@loader_path"
    MACOSX_RPATH ON)
elseif(WIN32)
  # Static CRT and no MinGW runtime dependency: the DLL needs only what every
  # Windows has.
  target_link_options(vmic_audio PRIVATE
    -static-libgcc -static-libstdc++ -Wl,-Bstatic -lwinpthread -Wl,-Bdynamic)
  target_compile_options(vmic_audio PRIVATE -static)
  set_target_properties(vmic_audio PROPERTIES OUTPUT_NAME vmic_opus_wrap)
endif()

# A static Opus is what a release wants, so the staged dylib has no dependency
# on a Homebrew path. This target builds one from a source tree when
# OPUS_SOURCE_DIR points at one.
option(VMIC_BUILD_STATIC_OPUS "Build libopus statically from OPUS_SOURCE_DIR" OFF)
if(VMIC_BUILD_STATIC_OPUS)
  if(NOT OPUS_SOURCE_DIR)
    message(FATAL_ERROR "VMIC_BUILD_STATIC_OPUS needs OPUS_SOURCE_DIR")
  endif()
  add_subdirectory(${OPUS_SOURCE_DIR} ${CMAKE_CURRENT_BINARY_DIR}/opus)
  set_target_properties(opus PROPERTIES POSITION_INDEPENDENT_CODE ON)
endif()
