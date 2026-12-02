#!/bin/sh
# 使用 Android SDK 36 和 JDK 17 生成随 Go 二进制一起分发的 DEX。
set -eu
cd "$(dirname "$0")"
sdk=${ANDROID_HOME:-${ANDROID_SDK_ROOT:-$HOME/Library/Android/sdk}}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/classes" "$tmp/dex"
javac --release 8 -g:none -encoding UTF-8 -classpath "$sdk/platforms/android-36/android.jar" -d "$tmp/classes" Hotspot.java ClipboardImage.java WifiProxy.java UiHierarchy.java
(cd "$tmp/classes" && jar cf "$tmp/classes.jar" .)
"$sdk/build-tools/36.0.0/d8" --release --min-api 30 --lib "$sdk/platforms/android-36/android.jar" --output "$tmp/dex" "$tmp/classes.jar"
case "${1:-build}" in
 build) cp "$tmp/dex/classes.dex" classes.dex ;;
 verify) cmp "$tmp/dex/classes.dex" classes.dex ;;
 *) exit 2 ;;
esac
