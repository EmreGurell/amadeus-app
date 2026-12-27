#!/bin/bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BUILD_DIR="$SCRIPT_DIR/build"
APP_DIR="$SCRIPT_DIR/build/AmadeusVoice.app"
ARM64_TARGET="arm64-apple-macosx26.0"
X86_64_TARGET="x86_64-apple-macosx26.0"
ARM64_BINARY="$BUILD_DIR/AmadeusVoice-arm64"
X86_64_BINARY="$BUILD_DIR/AmadeusVoice-x86_64"
UNIVERSAL_BINARY="$APP_DIR/Contents/MacOS/AmadeusVoice"

mkdir -p "$BUILD_DIR" "$APP_DIR/Contents/MacOS"
cp "$SCRIPT_DIR/Info.plist" "$APP_DIR/Contents/Info.plist"
# The microphone permission follows this id: an existing install keeps its own.
HELPER_ID="${AMADEUS_HELPER_ID:-app.amadeus.voice}"
plutil -replace CFBundleIdentifier -string "$HELPER_ID" "$APP_DIR/Contents/Info.plist"
plutil -lint "$APP_DIR/Contents/Info.plist"

swiftc -O \
  -target "$ARM64_TARGET" \
  -module-cache-path "$BUILD_DIR/module-cache-arm64" \
  -framework AppKit \
  -framework AVFAudio \
  -framework AVFoundation \
  -framework Speech \
  "$SCRIPT_DIR/VoiceProbe.swift" \
  "$SCRIPT_DIR/ListenWindow.swift" \
  "$SCRIPT_DIR/LiveVoice.swift" \
  -o "$ARM64_BINARY"

swiftc -O \
  -target "$X86_64_TARGET" \
  -module-cache-path "$BUILD_DIR/module-cache-x86_64" \
  -framework AppKit \
  -framework AVFAudio \
  -framework AVFoundation \
  -framework Speech \
  "$SCRIPT_DIR/VoiceProbe.swift" \
  "$SCRIPT_DIR/ListenWindow.swift" \
  "$SCRIPT_DIR/LiveVoice.swift" \
  -o "$X86_64_BINARY"

lipo -create "$ARM64_BINARY" "$X86_64_BINARY" -output "$UNIVERSAL_BINARY"

# A release names its identity (scripts/release); notarization then also wants
# the hardened runtime, which closes the microphone unless it is asked for.
if [[ -n "${AMADEUS_HELPER_IDENTITY:-}" ]]; then
  codesign --force --options runtime --timestamp --sign "$AMADEUS_HELPER_IDENTITY" \
    --entitlements "$SCRIPT_DIR/../dashboard-v2/src-tauri/entitlements.plist" \
    --identifier "$HELPER_ID" "$APP_DIR"
else
  codesign --force --deep --sign - --identifier "$HELPER_ID" "$APP_DIR"
fi
plutil -lint "$APP_DIR/Contents/Info.plist"
