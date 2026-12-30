#!/bin/sh
# 发布 iOS 的 Ad Hoc 安装包：打 ipa，连同安装清单、安装页和 latest.json 传到 R2，
# 在 iPhone 的 Safari 里打开 https://posse.shaoyan.uk/ios/index.html 点安装；装过的 App 读 latest.json 在首页提示更新。
#
#   scripts/ios-adhoc.sh 0.1.1          先在 mobile/CHANGELOG.md 写好 "## 0.1.1" 一节（可以不提交），脚本把版本号写进
#                                       mobile/pubspec.yaml，连同 CHANGELOG 提交成 chore(release): 发布 iOS 0.1.1，再打包上传
#   scripts/ios-adhoc.sh                CHANGELOG 最上面一节的版本和 pubspec.yaml 不同时发这一版（同上，提交后打包上传）；
#                                       相同时不改版本，按现在的版本重新打包上传（登记了新设备、上传失败后重跑）
#   scripts/ios-adhoc.sh --ci [0.1.1]   CI 只读模式：不改文件也不提交，校验 pubspec.yaml 与 CHANGELOG.md 版本一致后打包上传
#   scripts/ios-adhoc.sh --no-upload    仅打包与校验产物，不检查或上传 R2
#
# 只有在开发者账号里登记过 UDID 的设备装得上：Ad Hoc 描述文件打包时列进这些设备，
# 新设备登记后要重新运行。构建号取提交数加 8，iOS 按构建号覆盖安装、不清数据，App 也按构建号判断有没有新版本。
# 无 Apple ID 登录模式：配置 ASC_API_KEY_PATH / ASC_API_KEY_ID / ASC_API_ISSUER_ID（或 ~/Library/Application Support/Posse/asc.env）
# 改走 xcodebuild archive + -exportArchive 的 App Store Connect API Key 自动拉取描述文件。
# R2 上传模式：配置 R2_ACCESS_KEY_ID / R2_SECRET_ACCESS_KEY 与 R2_ACCOUNT_ID（或 R2_ENDPOINT，亦支持 ~/Library/Application Support/Posse/r2.env）
# 自动改走纯 Go tools/r2upload 并发直传，否则回退 wrangler。
set -eu
cd "$(dirname "$0")/.."
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"

ci_mode=0
if [ "${CI:-}" = "true" ] || [ "${POSSE_IOS_CI:-0}" = "1" ]; then
	ci_mode=1
fi
no_upload=0
while [ $# -gt 0 ]; do
	case "$1" in
	--ci)
		ci_mode=1
		shift
		;;
	--no-upload)
		no_upload=1
		shift
		;;
	--)
		shift
		break
		;;
	-*)
		echo "未知选项：$1" >&2
		exit 1
		;;
	*)
		break
		;;
	esac
done
if [ $# -gt 1 ]; then
	echo "用法：$0 [--ci] [--no-upload] [版本号]" >&2
	exit 1
fi

bucket=posse-updates
prefix=ios
base=$(plutil -extract updates.url raw mygo.json)/$prefix
changelog=mobile/CHANGELOG.md
# 要求 iOS 27.1+ SDK：旧 SDK 打出的包在 iPhone Duo 展开内屏时会落入兼容窗口
min_ios_sdk=27.1

work_dir=$(mktemp -d)
cleanup() {
	rm -rf "$work_dir"
}
trap cleanup EXIT

run_flutter() {
	if [ -n "${FLUTTER_BIN:-}" ]; then
		"$FLUTTER_BIN" "$@"
	elif command -v fvm >/dev/null 2>&1; then
		fvm flutter "$@"
	else
		flutter "$@"
	fi
}

# 可选加载本机 R2 S3 凭证文件（不入库）：配置后改走纯 Go 并发直传，免除 CI 登录 wrangler
r2_env="${POSSE_R2_ENV:-$HOME/Library/Application Support/Posse/r2.env}"
if [ -z "${R2_ACCESS_KEY_ID:-}" ] && [ -f "$r2_env" ]; then
	set -a
	# shellcheck disable=SC1090
	. "$r2_env"
	set +a
fi

r2_mode=wrangler
if [ -n "${R2_ACCESS_KEY_ID:-}" ] && [ -n "${R2_SECRET_ACCESS_KEY:-}" ] && { [ -n "${R2_ENDPOINT:-}" ] || [ -n "${R2_ACCOUNT_ID:-}" ]; }; then
	r2_mode=s3
fi

wrangler() { npx --yes wrangler@4 "$@"; }

# 可选加载本机 App Store Connect API Key 配置（不入库）：配置后无需本机 Xcode 登录 Apple ID
asc_env="${POSSE_ASC_ENV:-$HOME/Library/Application Support/Posse/asc.env}"
if [ -z "${ASC_API_KEY_ID:-}" ] && [ -f "$asc_env" ]; then
	set -a
	# shellcheck disable=SC1090
	. "$asc_env"
	set +a
fi

asc_mode=0
if [ -n "${ASC_API_KEY_PATH:-}" ] || [ -n "${ASC_API_KEY_ID:-}" ] || [ -n "${ASC_API_ISSUER_ID:-}" ]; then
	if [ -z "${ASC_API_KEY_PATH:-}" ] || [ -z "${ASC_API_KEY_ID:-}" ] || [ -z "${ASC_API_ISSUER_ID:-}" ]; then
		echo "ASC_API_KEY_PATH、ASC_API_KEY_ID、ASC_API_ISSUER_ID 必须同时配置" >&2
		exit 1
	fi
	if [ ! -f "$ASC_API_KEY_PATH" ]; then
		echo "ASC_API_KEY_PATH 文件不存在：$ASC_API_KEY_PATH" >&2
		exit 1
	fi
	# xcodebuild -authenticationKeyPath 要求绝对路径
	asc_key_abs="$(cd "$(dirname "$ASC_API_KEY_PATH")" && pwd)/$(basename "$ASC_API_KEY_PATH")"
	asc_mode=1
fi

sdk_ge() { # sdk_ge <当前版本> <最低版本>：先验严格数字格式，再按段逐位比较
	awk -v a="$1" -v b="$2" 'BEGIN {
		if (a !~ /^[0-9]+(\.[0-9]+)*$/ || b !~ /^[0-9]+(\.[0-9]+)*$/) exit 1
		na = split(a, pa, "."); nb = split(b, pb, ".")
		n = na > nb ? na : nb
		for (i = 1; i <= n; i++) {
			va = (i <= na ? pa[i] + 0 : 0)
			vb = (i <= nb ? pb[i] + 0 : 0)
			if (va > vb) exit 0
			if (va < vb) exit 1
		}
		exit 0
	}'
}
ios_sdk_of() {
	if [ $# -gt 0 ] && [ -n "$1" ]; then
		DEVELOPER_DIR="$1" xcrun --sdk iphoneos --show-sdk-version 2>/dev/null || true
	else
		xcrun --sdk iphoneos --show-sdk-version 2>/dev/null || true
	fi
}
if [ -n "${DEVELOPER_DIR:-}" ]; then
	if [ ! -d "$DEVELOPER_DIR" ]; then
		echo "DEVELOPER_DIR=${DEVELOPER_DIR} 路径不存在" >&2
		exit 1
	fi
	ios_sdk=$(ios_sdk_of "$DEVELOPER_DIR")
	if [ -z "$ios_sdk" ]; then
		echo "DEVELOPER_DIR=${DEVELOPER_DIR} 无法探测 iphoneos SDK（路径无效或缺少 iOS SDK）" >&2
		exit 1
	fi
	if ! sdk_ge "$ios_sdk" "$min_ios_sdk"; then
		echo "DEVELOPER_DIR=${DEVELOPER_DIR} 的 iOS SDK 为 ${ios_sdk}，低于 ${min_ios_sdk}（iPhone Duo 会退回兼容模式）" >&2
		exit 1
	fi
else
	ios_sdk=$(ios_sdk_of)
	if [ -z "$ios_sdk" ] || ! sdk_ge "$ios_sdk" "$min_ios_sdk"; then
		best_dir=
		best_sdk=
		for app in /Applications/Xcode*.app; do
			cand="$app/Contents/Developer"
			[ -d "$cand" ] || continue
			ver=$(ios_sdk_of "$cand")
			[ -n "$ver" ] && sdk_ge "$ver" "$min_ios_sdk" || continue
			if [ -z "$best_sdk" ] || sdk_ge "$ver" "$best_sdk"; then
				best_dir=$cand
				best_sdk=$ver
			fi
		done
		if [ -z "$best_dir" ]; then
			echo "当前 Xcode 的 iOS SDK 为 ${ios_sdk:-未知}，且 /Applications 下找不到 iOS SDK >= ${min_ios_sdk} 的 Xcode（iPhone Duo 会退回兼容模式）" >&2
			exit 1
		fi
		echo "默认 Xcode 的 iOS SDK 为 ${ios_sdk:-未知}（低于 ${min_ios_sdk}），改用 ${best_dir}（iOS SDK ${best_sdk}）" >&2
		export DEVELOPER_DIR="$best_dir"
	fi
fi

# 先查上传凭证再打包/提交，免得编完或提交了传不上去
r2upload_bin="$work_dir/r2upload"
if [ "$no_upload" -eq 0 ]; then
	if [ "$r2_mode" = "s3" ]; then
		go build -o "$r2upload_bin" ./tools/r2upload
		if ! "$r2upload_bin" --bucket "$bucket" --check; then
			echo "R2 S3 凭证或存储桶 ${bucket} 校验失败" >&2
			exit 1
		fi
	else
		if ! wrangler whoami >/dev/null 2>&1; then
			echo "wrangler 没有登录：先运行 npx wrangler login（或配置 R2 S3 凭证）" >&2
			exit 1
		fi
	fi
fi

pubspec_version=$(sed -n 's/^version: \([0-9.]*\).*/\1/p' mobile/pubspec.yaml)
if [ "$ci_mode" -eq 1 ]; then
	if [ $# -gt 0 ]; then
		version=$1
		if [ "$version" != "$pubspec_version" ]; then
			echo "CI 模式要求 mobile/pubspec.yaml 版本（${pubspec_version:-未知}）与目标版本（${version}）一致，请先更新并提交再打 tag" >&2
			exit 1
		fi
	else
		version=$pubspec_version
	fi
	if [ -z "$version" ]; then
		echo "无法从 mobile/pubspec.yaml 读取版本号" >&2
		exit 1
	fi
	if ! grep -q "^## $version\$" "$changelog"; then
		echo "$changelog 里没有 \"## $version\" 一节：它是 App 里提示更新时显示的更新内容" >&2
		exit 1
	fi
else
	# 写了新一节的 CHANGELOG 就是要发新版，不带版本号也照这一节升，免得只换了构建号、版本号没动
	if [ $# -eq 0 ]; then
		latest=$(sed -n 's/^## \([0-9][0-9.]*\)$/\1/p' "$changelog" | head -n 1)
		if [ -n "$latest" ] && ! grep -q "^version: $latest+" mobile/pubspec.yaml; then
			set -- "$latest"
		fi
	fi
	if [ $# -gt 0 ]; then
		version=$1
		# 只允许 CHANGELOG 没提交：它和版本号放在同一个提交里；包外的改动（电脑端）不管
		if [ -n "$(git status --porcelain -- mobile internal/mquic internal/tslink | grep -v " $changelog\$" || true)" ]; then
			echo "mobile、internal/mquic 或 internal/tslink 除了 CHANGELOG.md 还有未提交的改动，先提交再发布" >&2
			exit 1
		fi
	else
		version=$pubspec_version
	fi
	if ! grep -q "^## $version\$" "$changelog"; then
		echo "$changelog 里没有 \"## $version\" 一节：它是 App 里提示更新时显示的更新内容" >&2
		exit 1
	fi
	if [ $# -gt 0 ] && ! grep -q "^version: $version+" mobile/pubspec.yaml; then
		sed -i '' "s/^version: .*/version: $version+1/" mobile/pubspec.yaml
		git add mobile/pubspec.yaml "$changelog"
		git commit -q -m "chore(release): 发布 iOS $version" -- mobile/pubspec.yaml "$changelog"
	fi
fi

bundle=$(grep -m1 'PRODUCT_BUNDLE_IDENTIFIER = ' mobile/ios/Runner.xcodeproj/project.pbxproj | sed 's/.*= \(.*\);/\1/')
# 构建号是提交数加 8：开源前把历史捋直去掉了 8 个合并提交，加回来让构建号接着 670 往上，已装的 App 才认得出新版
build=$(($(git rev-list --count HEAD) + 8))
if [ "$ci_mode" -eq 0 ] && [ -n "$(git status --porcelain -- mobile internal/mquic internal/tslink)" ]; then
	echo "注意：mobile、internal/mquic 或 internal/tslink 有未提交的改动，会一起打进包里" >&2
fi
# 这一版的更新内容：CHANGELOG 里 "## 版本" 下面的列表，一条一项（续行接到上一条后面）
# 中文条目在前，英文条目在 "### English" 小节里：notes 只取中文，notes_en 取英文
notes_of() { # notes_of <小节>：空串是中文条目（English 小节之前），English 是英文条目
	awk -v v="## $version" -v want="$1" '
		function flush() { if (item != "") print item; item = "" }
		$0 == v { on = 1; next }
		on && /^## / { exit }
		on && /^### / { flush(); part = substr($0, 5); next }
		on && /^- / { flush(); if (part == want) item = substr($0, 3); next }
		# 续行接到上一条后面，英文隔一个空格
		on && /^[ \t]+[^ \t]/ && item != "" { sub(/^[ \t]+/, ""); item = item (want == "" ? "" : " ") $0; next }
		END { flush() }
	' "$changelog"
}
notes=$(notes_of "")
notes_en=$(notes_of English)

out=build/ios-adhoc
rm -rf "$out" mobile/build/ios/ipa mobile/build/ios/archive/Runner.xcarchive
mkdir -p "$out"
if [ "$asc_mode" -eq 1 ]; then
	# flutter build ipa 不透传 xcodebuild API Key 参数；且 --no-codesign 归档再重签容易丢失推送与 App Group entitlements。
	# 先生成 Generated.xcconfig 与 Dart defines，再直接用 xcodebuild 带 API Key 完成签名归档与 Ad Hoc 导出。
	(cd mobile && run_flutter build ios --release --config-only --build-number="$build" \
		--dart-define=POSSE_VERSION="$version" --dart-define=POSSE_BUILD="$build")
	archive_path="$(pwd)/mobile/build/ios/archive/Runner.xcarchive"
	ipa_dir="$(pwd)/mobile/build/ios/ipa"
	mkdir -p "$(dirname "$archive_path")" "$ipa_dir"
	xcodebuild archive \
		-workspace "$(pwd)/mobile/ios/Runner.xcworkspace" \
		-scheme Runner \
		-configuration Release \
		-destination "generic/platform=iOS" \
		-archivePath "$archive_path" \
		COMPILER_INDEX_STORE_ENABLE=NO \
		-allowProvisioningUpdates \
		-authenticationKeyPath "$asc_key_abs" \
		-authenticationKeyID "$ASC_API_KEY_ID" \
		-authenticationKeyIssuerID "$ASC_API_ISSUER_ID"
	xcodebuild -exportArchive \
		-archivePath "$archive_path" \
		-exportPath "$ipa_dir" \
		-exportOptionsPlist "$(pwd)/mobile/ios/ExportOptions-adhoc.plist" \
		-allowProvisioningUpdates \
		-authenticationKeyPath "$asc_key_abs" \
		-authenticationKeyID "$ASC_API_KEY_ID" \
		-authenticationKeyIssuerID "$ASC_API_ISSUER_ID"
else
	(cd mobile && run_flutter build ipa --release --build-number="$build" --export-options-plist=ios/ExportOptions-adhoc.plist \
		--dart-define=POSSE_VERSION="$version" --dart-define=POSSE_BUILD="$build")
fi
ipa=$(ls mobile/build/ios/ipa/*.ipa)
cp "$ipa" "$out/Posse.ipa"
# 分步解包核对 Info.plist（DTSDKName + DTPlatformVersion）、Runner Mach-O LC_BUILD_VERSION，
# 以及最终签名 entitlements 与内嵌 Ad Hoc 描述文件，防止旧 SDK 或丢权限的包传上线。
verify_dir=$(mktemp -d)
if ! unzip -q "$out/Posse.ipa" \
	Payload/Runner.app/Info.plist \
	Payload/Runner.app/Runner \
	Payload/Runner.app/embedded.mobileprovision \
	Payload/Runner.app/PlugIns/PushService.appex/PushService \
	-d "$verify_dir"; then
	rm -rf "$verify_dir"
	echo "无法从 Posse.ipa 提取 Info.plist、Runner、PushService 或 embedded.mobileprovision，中止上传" >&2
	exit 1
fi
built_sdk_name=$(plutil -extract DTSDKName raw "$verify_dir/Payload/Runner.app/Info.plist" 2>/dev/null || true)
built_sdk_ver=$(printf '%s' "$built_sdk_name" | sed -n 's/^iphoneos\([0-9][0-9.]*\)$/\1/p')
built_platform_ver=$(plutil -extract DTPlatformVersion raw "$verify_dir/Payload/Runner.app/Info.plist" 2>/dev/null || true)
macho_build=$(xcrun vtool -show-build "$verify_dir/Payload/Runner.app/Runner" 2>/dev/null || true)
macho_ios_sdk=$(printf '%s\n' "$macho_build" | awk '
	$1 == "cmd" && $2 == "LC_BUILD_VERSION" { in_bv = 1; plat = ""; next }
	in_bv && $1 == "platform" { plat = $2; next }
	in_bv && $1 == "sdk" && plat == "IOS" { print $2; exit }
')
runner_ent=$(codesign -d --entitlements :- "$verify_dir/Payload/Runner.app/Runner" 2>/dev/null || true)
push_ent=$(codesign -d --entitlements :- "$verify_dir/Payload/Runner.app/PlugIns/PushService.appex/PushService" 2>/dev/null || true)
provisioned_devices=$(security cms -D -i "$verify_dir/Payload/Runner.app/embedded.mobileprovision" 2>/dev/null |
	plutil -extract ProvisionedDevices xml1 -o - - 2>/dev/null | grep -c '<string>' || true)
rm -rf "$verify_dir"
if [ -z "$built_sdk_ver" ] || ! sdk_ge "$built_sdk_ver" "$min_ios_sdk"; then
	echo "打出的 Posse.ipa DTSDKName 为 ${built_sdk_name:-未知}，低于 iphoneos${min_ios_sdk}，中止上传" >&2
	exit 1
fi
if [ -z "$built_platform_ver" ] || ! sdk_ge "$built_platform_ver" "$min_ios_sdk"; then
	echo "打出的 Posse.ipa DTPlatformVersion 为 ${built_platform_ver:-未知}，低于 ${min_ios_sdk}，中止上传" >&2
	exit 1
fi
if [ -z "$macho_ios_sdk" ] || ! sdk_ge "$macho_ios_sdk" "$min_ios_sdk"; then
	echo "打出的 Runner Mach-O LC_BUILD_VERSION (IOS) sdk 为 ${macho_ios_sdk:-未知}，低于 ${min_ios_sdk}，中止上传" >&2
	exit 1
fi
if ! printf '%s' "$runner_ent" | grep -q '<key>aps-environment</key><string>production</string>' &&
	! printf '%s' "$runner_ent" | tr -d '\n\r\t ' | grep -q '<key>aps-environment</key><string>production</string>'; then
	echo "打出的 Runner 缺少 production aps-environment entitlement，中止上传" >&2
	exit 1
fi
if ! printf '%s' "$runner_ent" | grep -q "group.${bundle}"; then
	echo "打出的 Runner 缺少 App Group（group.${bundle}）entitlement，中止上传" >&2
	exit 1
fi
if ! printf '%s' "$push_ent" | grep -q "group.${bundle}"; then
	echo "打出的 PushService 缺少 App Group（group.${bundle}）entitlement，中止上传" >&2
	exit 1
fi
if [ "${provisioned_devices:-0}" -lt 1 ]; then
	echo "打出的 embedded.mobileprovision 未包含 Ad Hoc 设备列表，中止上传" >&2
	exit 1
fi
echo "已核验 Posse.ipa：iOS SDK ${built_sdk_ver}，Mach-O SDK ${macho_ios_sdk}，Ad Hoc 设备数 ${provisioned_devices}"
sips -z 57 57 mobile/assets/icon.png --out "$out/icon-57.png" >/dev/null
cp mobile/assets/icon.png "$out/icon-512.png"

# itms-services 按这份清单下载、安装；bundle-version 只用来显示，装哪个版本看 ipa
cat >"$out/manifest.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>items</key>
	<array>
		<dict>
			<key>assets</key>
			<array>
				<dict><key>kind</key><string>software-package</string><key>url</key><string>$base/Posse-$version-$build.ipa</string></dict>
				<dict><key>kind</key><string>display-image</string><key>url</key><string>$base/icon-57.png</string></dict>
				<dict><key>kind</key><string>full-size-image</string><key>url</key><string>$base/icon-512.png</string></dict>
			</array>
			<key>metadata</key>
			<dict>
				<key>bundle-identifier</key><string>$bundle</string>
				<key>bundle-version</key><string>$version</string>
				<key>kind</key><string>software</string>
				<key>title</key><string>Posse</string>
			</dict>
		</dict>
	</array>
</dict>
</plist>
EOF

size=$(stat -f%z "$out/Posse.ipa" | awk '{ printf "%.1f MB", $1 / 1048576 }')
cat >"$out/index.html" <<EOF
<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>安装 Posse · iPhone 版</title>
<style>
body { font-family: -apple-system, sans-serif; margin: 0; padding: 48px 24px; text-align: center; color: #1d1d1f; }
img { width: 96px; height: 96px; border-radius: 22px; }
h1 { font-size: 24px; margin: 16px 0 10px; }
.meta { color: #86868b; font-size: 14px; }
a.install { display: inline-flex; align-items: center; gap: 8px; margin: 28px 0; padding: 12px 40px; border-radius: 22px; background: #e8743b; color: #fff; font-size: 17px; text-decoration: none; }
a.install.busy { opacity: .6; pointer-events: none; }
a.install.busy::before { content: ""; width: 14px; height: 14px; border: 2px solid rgba(255,255,255,.4); border-top-color: #fff; border-radius: 50%; animation: spin .8s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
ul.notes { text-align: left; max-width: 360px; margin: 0 auto 8px; padding-left: 20px; font-size: 15px; line-height: 1.6; }
.note { color: #86868b; font-size: 13px; line-height: 1.6; text-align: left; max-width: 360px; margin: 0 auto; }
.platform { display: inline-flex; align-items: center; gap: 6px; margin-bottom: 14px; padding: 5px 12px; border-radius: 14px; font-size: 14px; font-weight: 600; }
.platform svg { width: 16px; height: 16px; }
.wrong { display: none; max-width: 360px; margin: 0 auto 24px; padding: 12px 16px; border-radius: 12px; background: #fff4e5; color: #8a4b00; font-size: 14px; line-height: 1.5; text-align: left; }
.wrong a, .other a { color: inherit; font-weight: 600; }
.other { margin-top: 24px; color: #86868b; font-size: 13px; }
.platform.ios { background: #1d1d1f; color: #fff; }
@media (prefers-color-scheme: dark) { body { background: #000; color: #f5f5f7; } .platform.ios { background: #f5f5f7; color: #1d1d1f; } .wrong { background: #3a2a12; color: #ffcf8a; } }
</style>
</head>
<body>
<div class="wrong" id="wrong">这是 iPhone 版的安装页，安卓手机装不了。<a href="../android/index.html">去安卓下载页</a></div>
<img src="icon-512.png" alt="">
<h1>Posse</h1>
<div class="platform ios"><svg viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M16.37 1.43c0 1.14-.42 2.2-1.25 3.01-.83.82-1.84 1.3-2.93 1.21-.14-1.1.41-2.25 1.2-3.03.84-.82 2.04-1.33 2.98-1.19zM20.5 17.2c-.55 1.27-.81 1.84-1.52 2.96-.99 1.56-2.38 3.5-4.1 3.51-1.53.02-1.93-1-4.01-.98-2.08.01-2.52 1-4.05.98-1.72-.02-3.04-1.77-4.03-3.33C.02 15.97-.27 10.9 1.49 8.2c1.25-1.92 3.22-3.04 5.07-3.04 1.89 0 3.08 1.04 4.64 1.04 1.52 0 2.44-1.04 4.62-1.04 1.65 0 3.4.9 4.64 2.45-4.08 2.24-3.42 8.06.04 9.59z"/></svg>iPhone 版</div>
<div class="meta">${version}（${build}） · ${size} · $(TZ=Asia/Shanghai date -r "$out/Posse.ipa" '+%Y-%m-%d %H:%M')</div>
<a class="install" href="itms-services://?action=download-manifest&amp;url=$base/manifest.plist">安装到 iPhone</a>
<ul class="notes">
$(printf '%s\n' "$notes" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g' -e 's|.*|<li>&</li>|')
</ul>
<div class="note">
请用 Safari 打开这个页面。点安装后回到主屏幕看进度。<br>
只有登记过的 iPhone 能装，其他设备会提示无法安装。
</div>
<p class="other">安卓手机请到 <a href="../android/index.html">安卓下载页</a></p>
<script>
// 安卓手机打开了这一页：顶上提示去安卓下载页
if (/Android/i.test(navigator.userAgent)) document.getElementById("wrong").style.display = "block";
// 点了以后系统要过几秒才弹安装确认，期间按钮转圈、点不动，免得连点弹出好几次；
// 用户在弹框里取消的话页面收不到消息，过一会儿恢复成能再点
const a = document.querySelector("a.install");
a.addEventListener("click", (e) => {
	if (a.classList.contains("busy")) { e.preventDefault(); return; }
	a.classList.add("busy");
	a.textContent = "正在请求安装…";
	setTimeout(() => { a.classList.remove("busy"); a.textContent = "安装到 iPhone"; }, 15000);
});
</script>
</body>
</html>
EOF

# App 按它判断有没有新版本、显示更新内容，点「更新」打开 install
printf '%s\n' "$notes" | jq -R . | jq -s \
	--argjson notes_en "$(printf '%s\n' "$notes_en" | jq -R . | jq -s 'map(select(. != ""))')" \
	--arg version "$version" --argjson build "$build" --arg size "$size" \
	--arg install "itms-services://?action=download-manifest&url=$base/manifest.plist" \
	'{version: $version, build: $build, size: $size, notes: map(select(. != "")), notes_en: $notes_en, install: $install}' >"$out/latest.json"

if [ "$no_upload" -eq 1 ]; then
	echo "已构建并核验 ${version}（${build}），已跳过上传（--no-upload）：$out/Posse.ipa"
	exit 0
fi

if [ "$r2_mode" = "s3" ]; then
	# 先传包和图标，barrier 确认落桶后再传清单、安装页和 latest.json
	{
		printf 'put\t%s/Posse-%s-%s.ipa\t%s/Posse.ipa\tapplication/octet-stream\n' "$prefix" "$version" "$build" "$out"
		printf 'put\t%s/icon-57.png\t%s/icon-57.png\timage/png\tno-cache\n' "$prefix" "$out"
		printf 'put\t%s/icon-512.png\t%s/icon-512.png\timage/png\tno-cache\n' "$prefix" "$out"
		printf 'barrier\n'
		printf 'put\t%s/manifest.plist\t%s/manifest.plist\tapplication/xml\tno-cache\n' "$prefix" "$out"
		printf 'put\t%s/index.html\t%s/index.html\ttext/html; charset=utf-8\tno-cache\n' "$prefix" "$out"
		printf 'put\t%s/latest.json\t%s/latest.json\tapplication/json\tno-cache\n' "$prefix" "$out"
	} | "$r2upload_bin" --bucket "$bucket" --concurrency 4 --batch
else
	put() { # put <键> <文件> <类型> [缓存]
		wrangler r2 object put "$bucket/$prefix/$1" --file "$2" --content-type "$3" ${4:+--cache-control "$4"} --remote
	}
	# 先传包和图标，最后传清单和安装页
	put "Posse-$version-$build.ipa" "$out/Posse.ipa" application/octet-stream
	put icon-57.png "$out/icon-57.png" image/png no-cache
	put icon-512.png "$out/icon-512.png" image/png no-cache
	put manifest.plist "$out/manifest.plist" application/xml no-cache
	put index.html "$out/index.html" "text/html; charset=utf-8" no-cache
	put latest.json "$out/latest.json" application/json no-cache
fi

echo "已发布 ${version}（${build}）：$base/index.html"
