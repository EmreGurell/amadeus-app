#!/bin/bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BUILD_DIR="$SCRIPT_DIR/build"
CACHE_DIR="$BUILD_DIR/cache"
VERSION="1.9.4"
EXPECTED_SHA256="57e280cee375ab02425b806ad5146b99f6eb9357e3c2b31357c8a6af2e2e44ae"
ARCHIVE="$CACHE_DIR/whisper.cpp-$VERSION.tar.gz"
ARCHIVE_URL="https://github.com/ggml-org/whisper.cpp/archive/refs/tags/v$VERSION.tar.gz"
SOURCE_DIR="$BUILD_DIR/whisper.cpp-$VERSION"
SOURCE_STAGE="$BUILD_DIR/.whisper.cpp-$VERSION-source-$$"
ARM64_BUILD="$BUILD_DIR/whisper.cpp-$VERSION-arm64"
X86_64_BUILD="$BUILD_DIR/whisper.cpp-$VERSION-x86_64"
ARM64_BINARY="$BUILD_DIR/whisper-cli-arm64"
X86_64_BINARY="$BUILD_DIR/whisper-cli-x86_64"
UNIVERSAL_BINARY="$BUILD_DIR/whisper-cli"
STAMP="$BUILD_DIR/whisper-cli-build.stamp"
TEMP_BINARY="$BUILD_DIR/whisper-cli.tmp.$$"
TEMP_STAMP="$STAMP.tmp.$$"

mkdir -p "$CACHE_DIR"
if [[ ! -f "$ARCHIVE" ]]; then
  TEMP_ARCHIVE="$ARCHIVE.part"
  rm -f "$TEMP_ARCHIVE"
  curl --fail --location --retry 2 "$ARCHIVE_URL" --output "$TEMP_ARCHIVE"
  mv "$TEMP_ARCHIVE" "$ARCHIVE"
fi

ACTUAL_SHA256="$(shasum -a 256 "$ARCHIVE" | awk '{print $1}')"
if [[ "$ACTUAL_SHA256" != "$EXPECTED_SHA256" ]]; then
  echo "whisper.cpp arşiv SHA-256 uyuşmuyor: $ACTUAL_SHA256" >&2
  exit 1
fi

if [[ -x "$UNIVERSAL_BINARY" && -f "$STAMP" ]] \
  && [[ "$(cat "$STAMP")" == "$VERSION $EXPECTED_SHA256" ]] \
  && lipo "$UNIVERSAL_BINARY" -verify_arch arm64 >/dev/null 2>&1 \
  && lipo "$UNIVERSAL_BINARY" -verify_arch x86_64 >/dev/null 2>&1; then
  echo "whisper-cli $VERSION hazır; kaynak SHA-256 değişmedi."
  exit 0
fi

cleanup() {
  rm -f "$TEMP_BINARY" "$TEMP_STAMP"
  rm -rf "$SOURCE_STAGE"
}
trap cleanup EXIT

rm -rf "$SOURCE_DIR" "$SOURCE_STAGE"
mkdir -p "$SOURCE_STAGE"
tar -xzf "$ARCHIVE" -C "$SOURCE_STAGE"
mv "$SOURCE_STAGE/whisper.cpp-$VERSION" "$SOURCE_DIR"

build_architecture() {
  local architecture="$1"
  local build_directory="$2"
  local output_binary="$3"

  cmake -S "$SOURCE_DIR" -B "$build_directory" \
    -DBUILD_SHARED_LIBS=OFF \
    -DGGML_METAL=ON \
    -DGGML_METAL_EMBED_LIBRARY=ON \
    -DWHISPER_BUILD_TESTS=OFF \
    -DWHISPER_BUILD_SERVER=OFF \
    -DWHISPER_SDL2=OFF \
    -DGGML_NATIVE=OFF \
    -DGIT_EXECUTABLE=/usr/bin/false \
    -DCMAKE_OSX_ARCHITECTURES="$architecture" \
    -DCMAKE_OSX_DEPLOYMENT_TARGET=13.5 \
    -DCMAKE_BUILD_TYPE=Release
  cmake --build "$build_directory" -j --target whisper-cli
  cp "$build_directory/bin/whisper-cli" "$output_binary"
}

build_architecture arm64 "$ARM64_BUILD" "$ARM64_BINARY"
build_architecture x86_64 "$X86_64_BUILD" "$X86_64_BINARY"
lipo -create "$ARM64_BINARY" "$X86_64_BINARY" -output "$TEMP_BINARY"
codesign --force --sign - "$TEMP_BINARY"
lipo "$TEMP_BINARY" -verify_arch arm64
lipo "$TEMP_BINARY" -verify_arch x86_64
mv "$TEMP_BINARY" "$UNIVERSAL_BINARY"
printf '%s %s\n' "$VERSION" "$EXPECTED_SHA256" > "$TEMP_STAMP"
mv "$TEMP_STAMP" "$STAMP"

echo "whisper-cli $VERSION universal binary hazır:"
lipo -info "$UNIVERSAL_BINARY"
otool -L "$UNIVERSAL_BINARY"
