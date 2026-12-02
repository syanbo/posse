#!/bin/sh
# 上游发布件原样校验后取用；只拆 ADB 的架构，MyGo 在打包时签可执行文件。
set -eu
cd "$(dirname "$0")/.."

check() {
	printf '%s  %s\n' "$1" "$2" | shasum -a 256 -c --quiet
}

common=plugins/android/resources/darwin/android
server_hash=deacb991ed2509715160ffdc7907e47b4160eb30d1566217e9047fd5b8850cae
license_hash=01c12035bf35af37241298dc7ad538eb2a07e5c940437bc6876feeaa9d1951d0
notice_hash=9be9b3c08eef0c7fa423829c0607ee6d301e827a0aae6d1ea98602d562315085
tools_hash=1820078db90bf21628d257ff052528af1c61bb48f754b3555648f5652fa35d78

case "${1:-verify}" in
refresh)
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	curl -fsSL --retry 3 -o "$tmp/platform-tools.zip" https://dl.google.com/android/repository/platform-tools_r35.0.2-darwin.zip
	curl -fsSL --retry 3 -o "$tmp/scrcpy-server" https://github.com/Genymobile/scrcpy/releases/download/v4.1/scrcpy-server-v4.1
	curl -fsSL --retry 3 -o "$tmp/LICENSE" https://raw.githubusercontent.com/Genymobile/scrcpy/v4.1/LICENSE
	check "$tools_hash" "$tmp/platform-tools.zip"
	check "$server_hash" "$tmp/scrcpy-server"
	check "$license_hash" "$tmp/LICENSE"
	unzip -q "$tmp/platform-tools.zip" platform-tools/adb platform-tools/NOTICE.txt -d "$tmp"
	lipo "$tmp/platform-tools/adb" -thin arm64 -output "$tmp/adb-arm64"
	lipo "$tmp/platform-tools/adb" -thin x86_64 -output "$tmp/adb-amd64"
	for arch in arm64 amd64; do
		dir="plugins/android/resources/darwin-$arch/android"
		mkdir -p "$dir"
		install -m 0755 "$tmp/adb-$arch" "$dir/adb"
	done
	mkdir -p "$common/licenses"
	install -m 0644 "$tmp/scrcpy-server" "$common/scrcpy-server"
	install -m 0644 "$tmp/LICENSE" "$common/licenses/scrcpy-LICENSE"
	gzip -nc "$tmp/platform-tools/NOTICE.txt" >"$common/licenses/platform-tools-NOTICE.txt.gz"
	;;
verify) ;;
*) echo "Usage: $0 [verify|refresh]" >&2; exit 2 ;;
esac

check 4e9b180eaa211ae0e3e05571b7c9eee13f4330ad540f9a8f995d7737e664d891 plugins/android/resources/darwin-arm64/android/adb
check e9ca0b2a1f711609138733346e4825a80e33e4d0aaec025200350e62928f3d65 plugins/android/resources/darwin-amd64/android/adb
check "$server_hash" "$common/scrcpy-server"
check "$license_hash" "$common/licenses/scrcpy-LICENSE"
test "$(gzip -dc "$common/licenses/platform-tools-NOTICE.txt.gz" | shasum -a 256 | cut -d' ' -f1)" = "$notice_hash"
