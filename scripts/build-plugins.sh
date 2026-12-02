#!/usr/bin/env bash
# 构建官方插件产物（posse.ios / posse.android）：
#   scripts/build-plugins.sh [--dev-link <posse-home>] [--arch arm64|amd64] [--sign <identity>] [--notarize <profile>] [--release <out-dir>]
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
ARCH="${GOARCH:-$(uname -m)}"
case "$ARCH" in
  arm64|aarch64) ARCH="arm64" ;;
  x86_64|amd64)  ARCH="amd64" ;;
  *) echo "unsupported arch: $ARCH" >&2; exit 2 ;;
esac

DEV_LINK_HOME=""
RELEASE_DIR=""
NOTARIZE_PROFILE=""
SIGN_ID="${POSSE_SIGN_IDENTITY:--}"
OUT_BASE="$ROOT/build/plugins/darwin-$ARCH"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dev-link) DEV_LINK_HOME="$2"; shift 2 ;;
    --arch)     ARCH="$2"; OUT_BASE="$ROOT/build/plugins/darwin-$ARCH"; shift 2 ;;
    --sign)     SIGN_ID="$2"; shift 2 ;;
    --notarize) NOTARIZE_PROFILE="$2"; shift 2 ;;
    --release)  RELEASE_DIR="$2"; shift 2 ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
done

LDFLAGS=""
if [[ -n "$RELEASE_DIR" ]]; then
  LDFLAGS="-s -w"
fi

export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"

codesign_item() {
  local target="$1"
  local ent="${2:-}"
  if [[ "$SIGN_ID" == "-" ]]; then
    if [[ -n "$ent" ]]; then
      codesign --force --sign - --entitlements "$ent" "$target"
    else
      codesign --force --sign - "$target"
    fi
  else
    if [[ -n "$ent" ]]; then
      codesign --force --options runtime --timestamp --sign "$SIGN_ID" --entitlements "$ent" "$target"
    else
      codesign --force --options runtime --timestamp --sign "$SIGN_ID" "$target"
    fi
  fi
}

build_ios() {
  local dir="$OUT_BASE/posse.ios"
  local app="$dir/bin/PossePluginIOS.app"
  rm -rf "$dir"
  mkdir -p "$app/Contents/MacOS" "$dir/skills"
  cp "$ROOT/plugins/ios/plugin.json" "$dir/plugin.json"
  cp "$ROOT/plugins/ios/Info.plist" "$app/Contents/Info.plist"
  cp -R "$ROOT/plugins/ios/skills/posse-ios" "$dir/skills/"
  (cd "$ROOT" && GOARCH="$ARCH" GOOS=darwin go build -ldflags="$LDFLAGS" -o "$app/Contents/MacOS/posse-plugin-ios" ./plugins/ios/cmd/posse-plugin-ios)
  codesign_item "$app" "$ROOT/plugins/ios/entitlements.plist"
  echo "built posse.ios -> $dir"
}

build_android() {
  local dir="$OUT_BASE/posse.android"
  local app="$dir/bin/PossePluginAndroid.app"
  rm -rf "$dir"
  mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources/android" "$dir/skills"
  cp "$ROOT/plugins/android/plugin.json" "$dir/plugin.json"
  cp "$ROOT/plugins/android/Info.plist" "$app/Contents/Info.plist"
  cp -R "$ROOT/plugins/android/skills/posse-android" "$dir/skills/"
  cp "$ROOT/plugins/android/resources/darwin-$ARCH/android/adb" "$app/Contents/Resources/android/adb"
  cp "$ROOT/plugins/android/resources/darwin/android/scrcpy-server" "$app/Contents/Resources/android/scrcpy-server"
  chmod +x "$app/Contents/Resources/android/adb"
  (cd "$ROOT" && GOARCH="$ARCH" GOOS=darwin go build -ldflags="$LDFLAGS" -o "$app/Contents/MacOS/posse-plugin-android" ./plugins/android/cmd/posse-plugin-android)
  codesign_item "$app/Contents/Resources/android/adb"
  codesign_item "$app"
  echo "built posse.android -> $dir"
}

build_ios
build_android

if [[ -n "$DEV_LINK_HOME" ]]; then
  mkdir -p "$DEV_LINK_HOME/plugins"
  ln -sfn "$OUT_BASE/posse.ios" "$DEV_LINK_HOME/plugins/posse.ios"
  ln -sfn "$OUT_BASE/posse.android" "$DEV_LINK_HOME/plugins/posse.android"
  echo "linked official plugins into $DEV_LINK_HOME/plugins"
fi

if [[ -n "$RELEASE_DIR" ]]; then
  mkdir -p "$RELEASE_DIR"
  RELEASE_DIR="$(cd "$RELEASE_DIR" && pwd)"
  for id in posse.ios posse.android; do
    archive="$RELEASE_DIR/${id}-darwin-${ARCH}.zip"
    rm -f "$archive"
    (cd "$OUT_BASE" && ditto -c -k --sequesterRsrc --keepParent "$id" "$archive")
    if [[ -n "$NOTARIZE_PROFILE" ]]; then
      xcrun notarytool submit "$archive" --keychain-profile "$NOTARIZE_PROFILE" --wait
      for app_bundle in "$OUT_BASE/$id/bin/"*.app; do
        [[ -d "$app_bundle" ]] && xcrun stapler staple "$app_bundle"
      done
      rm -f "$archive"
      (cd "$OUT_BASE" && ditto -c -k --sequesterRsrc --keepParent "$id" "$archive")
    fi
    shasum -a 256 "$archive" > "${archive}.sha256"
    echo "packaged $archive"
  done
fi
