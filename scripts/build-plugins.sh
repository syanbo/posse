#!/usr/bin/env bash
# 构建官方插件产物（posse.ios / posse.android）：
#   scripts/build-plugins.sh [--dev-link <posse-home>] [--arch arm64|amd64] [--sign <identity>] [--notarize <profile>] [--release <out-dir>] [--only <posse.ios|posse.android>]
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
SIGN_ID="${POSSE_SIGN_IDENTITY:-}"
OUT_BASE="$ROOT/build/plugins/darwin-$ARCH"
ONLY_IDS=()

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dev-link) DEV_LINK_HOME="$2"; shift 2 ;;
    --arch)     ARCH="$2"; OUT_BASE="$ROOT/build/plugins/darwin-$ARCH"; shift 2 ;;
    --sign)     SIGN_ID="$2"; shift 2 ;;
    --notarize) NOTARIZE_PROFILE="$2"; shift 2 ;;
    --release)  RELEASE_DIR="$2"; shift 2 ;;
    --only)     ONLY_IDS+=("$2"); shift 2 ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
done

if [[ ${#ONLY_IDS[@]} -eq 0 ]]; then
  SELECTED_IDS=(posse.ios posse.android)
else
  SELECTED_IDS=("${ONLY_IDS[@]}")
fi
for id in "${SELECTED_IDS[@]}"; do
  case "$id" in
    posse.ios|posse.android) ;;
    *) echo "unknown plugin id: $id" >&2; exit 2 ;;
  esac
done

DEV_MODE=0
if [[ -n "$DEV_LINK_HOME" && -z "$RELEASE_DIR" ]]; then
  DEV_MODE=1
fi

# 开发模式默认复用 mygo.json 里的正式开发证书，保持 Designated Requirement 稳定（按 Bundle ID + Team ID 记住 TCC 授权），
# 避免 ad-hoc 签名每次重编改 CDHash 导致系统反复弹窗；非开发模式未传 --sign 时保留 ad-hoc 兜底。
if [[ -z "$SIGN_ID" ]]; then
  if [[ "$DEV_MODE" -eq 1 && -f "$ROOT/mygo.json" ]]; then
    SIGN_ID="$(plutil -extract macos.signingIdentity raw "$ROOT/mygo.json" 2>/dev/null || true)"
  fi
  SIGN_ID="${SIGN_ID:--}"
fi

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
    # 本地开发构建不联网打时间戳（与 dev-app.sh 一致），正式发版/公证保留 --timestamp。
    local ts_flag="--timestamp"
    if [[ "$DEV_MODE" -eq 1 && -z "$NOTARIZE_PROFILE" ]]; then
      ts_flag="--timestamp=none"
    fi
    if [[ -n "$ent" ]]; then
      codesign --force --options runtime "$ts_flag" --sign "$SIGN_ID" --entitlements "$ent" "$target"
    else
      codesign --force --options runtime "$ts_flag" --sign "$SIGN_ID" "$target"
    fi
  fi
}

patch_dev_plist() {
  local plist="$1"
  local bundle_id="$2"
  local display_name="$3"
  if [[ "$DEV_MODE" -ne 1 ]]; then
    return
  fi
  plutil -replace CFBundleIdentifier -string "$bundle_id" "$plist"
  plutil -replace CFBundleDisplayName -string "$display_name" "$plist"
}

build_ios() {
  local dir="$OUT_BASE/posse.ios"
  local app="$dir/bin/PossePluginIOS.app"
  local ver
  ver="$(plutil -extract version raw "$ROOT/plugins/ios/plugin.json")"
  rm -rf "$dir"
  mkdir -p "$app/Contents/MacOS" "$dir/skills"
  cp "$ROOT/plugins/ios/plugin.json" "$dir/plugin.json"
  cp "$ROOT/plugins/ios/Info.plist" "$app/Contents/Info.plist"
  plutil -replace CFBundleShortVersionString -string "$ver" "$app/Contents/Info.plist"
  patch_dev_plist "$app/Contents/Info.plist" "com.dengbo.posse.dev.plugin.ios" "Posse Plugin iOS Dev"
  cp -R "$ROOT/plugins/ios/skills/posse-ios" "$dir/skills/"
  (cd "$ROOT" && GOARCH="$ARCH" GOOS=darwin go build -ldflags="$LDFLAGS" -o "$app/Contents/MacOS/posse-plugin-ios" ./plugins/ios/cmd/posse-plugin-ios)
  codesign_item "$app" "$ROOT/plugins/ios/entitlements.plist"
  codesign --verify --strict "$app"
  echo "built posse.ios -> $dir"
}

build_android() {
  local dir="$OUT_BASE/posse.android"
  local app="$dir/bin/PossePluginAndroid.app"
  local ver
  ver="$(plutil -extract version raw "$ROOT/plugins/android/plugin.json")"
  rm -rf "$dir"
  mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources/android" "$dir/skills"
  cp "$ROOT/plugins/android/plugin.json" "$dir/plugin.json"
  cp "$ROOT/plugins/android/Info.plist" "$app/Contents/Info.plist"
  plutil -replace CFBundleShortVersionString -string "$ver" "$app/Contents/Info.plist"
  patch_dev_plist "$app/Contents/Info.plist" "com.dengbo.posse.dev.plugin.android" "Posse Plugin Android Dev"
  cp -R "$ROOT/plugins/android/skills/posse-android" "$dir/skills/"
  cp "$ROOT/plugins/android/resources/darwin-$ARCH/android/adb" "$app/Contents/Resources/android/adb"
  cp "$ROOT/plugins/android/resources/darwin/android/scrcpy-server" "$app/Contents/Resources/android/scrcpy-server"
  chmod +x "$app/Contents/Resources/android/adb"
  (cd "$ROOT" && GOARCH="$ARCH" GOOS=darwin go build -ldflags="$LDFLAGS" -o "$app/Contents/MacOS/posse-plugin-android" ./plugins/android/cmd/posse-plugin-android)
  codesign_item "$app/Contents/Resources/android/adb"
  codesign_item "$app"
  codesign --verify --strict "$app"
  echo "built posse.android -> $dir"
}

build_pids=()
for id in "${SELECTED_IDS[@]}"; do
  case "$id" in
    posse.ios)     build_ios & build_pids+=($!) ;;
    posse.android) build_android & build_pids+=($!) ;;
  esac
done
build_failed=0
for pid in "${build_pids[@]}"; do
  if ! wait "$pid"; then
    build_failed=1
  fi
done
if [[ "$build_failed" -ne 0 ]]; then
  exit 1
fi

if [[ -n "$DEV_LINK_HOME" ]]; then
  pdir="$DEV_LINK_HOME/plugins"
  mkdir -p "$pdir"
  # 复制到 $DEV_LINK_HOME/plugins 而非软链回仓库（仓库可能在 ~/Desktop 等受保护目录下），
  # 且用隐藏暂存目录原子替换，避免覆盖运行中二进制或被插件扫描器读到半成品。
  for id in "${SELECTED_IDS[@]}"; do
    dest="$pdir/$id"
    stage="$pdir/.staging-$id"
    backup="$pdir/.backup-$id"
    rm -rf "$stage" "$backup"
    ditto "$OUT_BASE/$id" "$stage"
    if [[ -L "$dest" ]]; then
      rm -f "$dest"
    elif [[ -d "$dest" ]]; then
      mv "$dest" "$backup"
    fi
    mv "$stage" "$dest"
    rm -rf "$backup"
  done
  printf '%s|%s|%s\n' "$ROOT" "$ARCH" "$SIGN_ID" > "$pdir/.dev-stamp"
  echo "installed official dev plugins into $pdir"
fi

package_plugin() {
  local id="$1"
  local archive="$RELEASE_DIR/${id}-darwin-${ARCH}.zip"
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
}

if [[ -n "$RELEASE_DIR" ]]; then
  mkdir -p "$RELEASE_DIR"
  RELEASE_DIR="$(cd "$RELEASE_DIR" && pwd)"
  pkg_pids=()
  for id in "${SELECTED_IDS[@]}"; do
    package_plugin "$id" &
    pkg_pids+=($!)
  done
  pkg_failed=0
  for pid in "${pkg_pids[@]}"; do
    if ! wait "$pid"; then
      pkg_failed=1
    fi
  done
  if [[ "$pkg_failed" -ne 0 ]]; then
    exit 1
  fi
fi
