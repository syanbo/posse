#!/bin/sh
# 发布安卓安装包：打 arm64 的 APK，连同下载页和 latest.json 传到 R2，
# 手机浏览器打开 https://posse.shaoyan.uk/android/index.html 下载安装；装过的 App 读 latest.json 在首页提示更新，应用内下载、交给系统安装器。
#
#   scripts/android-release.sh 0.1.4          先在 mobile/CHANGELOG.md 写好 "## 0.1.4" 一节（可以不提交），脚本把版本号写进
#                                             mobile/pubspec.yaml，连同 CHANGELOG 提交成 chore(release): 发布安卓 0.1.4，再打包上传
#   scripts/android-release.sh                CHANGELOG 最上面一节的版本和 pubspec.yaml 不同时发这一版（同上）；
#                                             相同时不改版本（比如 iOS 刚发过这一版），按现在的版本打包上传
#   scripts/android-release.sh --ci [0.1.4]   CI 只读模式：不改文件、不提交、禁止自动生成新签名证书，校验版本与正式签名后打包上传
#   scripts/android-release.sh --no-upload    仅打包与校验产物，不检查或上传 R2
#
# 版本号和 CHANGELOG 和 iOS 共用。构建号取提交数加 8，写成 versionCode，App 也按它判断有没有新版本。
# 发布证书在 ~/Library/Application Support/Posse/android/（或由 POSSE_ANDROID_KEY 指定 key.properties 路径），
# 丢了已装的 App 就不能覆盖更新，只能卸载重装、重新配对。
# R2 上传模式：配置 R2_ACCESS_KEY_ID / R2_SECRET_ACCESS_KEY 与 R2_ACCOUNT_ID（或 R2_ENDPOINT，亦支持 ~/Library/Application Support/Posse/r2.env）
# 自动改走纯 Go tools/r2upload 并发直传，否则回退 wrangler。
set -eu
cd "$(dirname "$0")/.."
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"

ci_mode=0
if [ "${CI:-}" = "true" ] || [ "${POSSE_ANDROID_CI:-0}" = "1" ]; then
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
prefix=android
base=$(jq -r .updates.url mygo.json)/$prefix
changelog=mobile/CHANGELOG.md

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

keys="$HOME/Library/Application Support/Posse/android"
key_props="${POSSE_ANDROID_KEY:-$keys/key.properties}"
if [ ! -f "$key_props" ]; then
	if [ "$ci_mode" -eq 1 ] || [ -n "${POSSE_ANDROID_KEY:-}" ]; then
		echo "找不到 Android 发布签名配置：${key_props}（禁止在 CI 中自动生成新证书，以免破坏覆盖更新）" >&2
		exit 1
	fi
	mkdir -p "$keys"
	chmod 700 "$keys"
	pass=$(openssl rand -hex 24)
	keytool -genkeypair -keystore "$keys/release.jks" -storetype PKCS12 -alias posse -keyalg RSA -keysize 4096 \
		-validity 36500 -storepass "$pass" -keypass "$pass" -dname "CN=Posse" >/dev/null
	printf 'storeFile=release.jks\nstorePassword=%s\nkeyAlias=posse\nkeyPassword=%s\n' "$pass" "$pass" >"$keys/key.properties"
	chmod 600 "$keys/key.properties" "$keys/release.jks"
	echo "已生成发布证书：${keys}（备份它，丢了已装的 App 收不到更新）" >&2
fi
store_file=$(sed -n 's/^storeFile=//p' "$key_props" | tr -d '\r' | head -n 1)
if [ -z "$store_file" ]; then
	echo "$key_props 缺少 storeFile 配置" >&2
	exit 1
fi
case "$store_file" in
/*) store_path="$store_file" ;;
*) store_path="$(dirname "$key_props")/$store_file" ;;
esac
if [ ! -f "$store_path" ]; then
	echo "找不到 Android 发布证书文件：$store_path" >&2
	exit 1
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
	if [ $# -eq 0 ]; then
		latest=$(sed -n 's/^## \([0-9][0-9.]*\)$/\1/p' "$changelog" | head -n 1)
		if [ -n "$latest" ] && ! grep -q "^version: $latest+" mobile/pubspec.yaml; then
			set -- "$latest"
		fi
	fi
	if [ $# -gt 0 ]; then
		version=$1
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
		git commit -q -m "chore(release): 发布安卓 $version" -- mobile/pubspec.yaml "$changelog"
	fi
fi

# 构建号是提交数加 8：开源前把历史捋直去掉了 8 个合并提交，加回来让构建号接着 670 往上，已装的 App 才认得出新版
build=$(($(git rev-list --count HEAD) + 8))
if [ "$ci_mode" -eq 0 ] && [ -n "$(git status --porcelain -- mobile internal/mquic internal/tslink)" ]; then
	echo "注意：mobile、internal/mquic 或 internal/tslink 有未提交的改动，会一起打进包里" >&2
fi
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

out=build/android-release
rm -rf "$out"
mkdir -p "$out"
# 只出 arm64：现在的安卓手机都是，三种架构合在一个包里大一倍多
(cd mobile && run_flutter build apk --release --target-platform android-arm64 --build-name="$version" --build-number="$build" \
	--dart-define=POSSE_VERSION="$version" --dart-define=POSSE_BUILD="$build")
apk=mobile/build/app/outputs/flutter-apk/app-release.apk
# 装不上的包不发：没用发布证书签（证书没读到时 gradle 会退回调试证书）的拒绝
sdk="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}"
if [ -z "$sdk" ] && [ -f mobile/android/local.properties ]; then
	sdk=$(sed -n 's/^sdk\.dir=//p' mobile/android/local.properties | tr -d '\r' | head -n 1)
fi
apksigner=$(ls -d "$sdk"/build-tools/*/apksigner 2>/dev/null | sort -V | tail -n 1 || true)
if [ -z "$apksigner" ] || [ ! -x "$apksigner" ]; then
	echo "找不到 Android build-tools 的 apksigner（ANDROID_HOME=${ANDROID_HOME:-空}）" >&2
	exit 1
fi
if ! "$apksigner" verify --print-certs "$apk" | grep -q "CN=Posse"; then
	echo "$apk 不是用发布证书签的" >&2
	exit 1
fi
echo "已核验 Posse.apk：正式证书签名有效（CN=Posse）"
cp "$apk" "$out/Posse.apk"
cp mobile/assets/icon.png "$out/icon-512.png"
file="Posse-$version-$build.apk"

size_bytes=$(wc -c <"$out/Posse.apk" | tr -d ' ')
size=$(awk -v b="$size_bytes" 'BEGIN { printf "%.1f MB", b / 1048576 }')
build_time=$(TZ=Asia/Shanghai date '+%Y-%m-%d %H:%M')
cat >"$out/index.html" <<EOF
<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>安装 Posse · 安卓版</title>
<style>
body { font-family: sans-serif; margin: 0; padding: 48px 24px; text-align: center; color: #1d1d1f; }
img { width: 96px; height: 96px; border-radius: 22px; }
h1 { font-size: 24px; margin: 16px 0 10px; }
.meta { color: #86868b; font-size: 14px; }
a.install { display: inline-block; margin: 28px 0; padding: 12px 40px; border-radius: 22px; background: #e8743b; color: #fff; font-size: 17px; text-decoration: none; }
ul.notes { text-align: left; max-width: 360px; margin: 0 auto 8px; padding-left: 20px; font-size: 15px; line-height: 1.6; }
.note { color: #86868b; font-size: 13px; line-height: 1.6; text-align: left; max-width: 360px; margin: 0 auto; }
.platform { display: inline-flex; align-items: center; gap: 6px; margin-bottom: 14px; padding: 5px 12px; border-radius: 14px; font-size: 14px; font-weight: 600; }
.platform svg { width: 16px; height: 16px; }
.wrong { display: none; max-width: 360px; margin: 0 auto 24px; padding: 12px 16px; border-radius: 12px; background: #fff4e5; color: #8a4b00; font-size: 14px; line-height: 1.5; text-align: left; }
.wrong a, .other a { color: inherit; font-weight: 600; }
.other { margin-top: 24px; color: #86868b; font-size: 13px; }
.platform.android { background: #3ddc84; color: #073042; }
@media (prefers-color-scheme: dark) { body { background: #000; color: #f5f5f7; } .wrong { background: #3a2a12; color: #ffcf8a; } }
</style>
</head>
<body>
<div class="wrong" id="wrong">这是安卓版的下载页，iPhone、iPad 装不了。<a href="../ios/index.html">去 iPhone 安装页</a></div>
<img src="icon-512.png" alt="">
<h1>Posse</h1>
<div class="platform android"><svg viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M17.6 9.48l1.84-3.18a.5.5 0 0 0-.87-.5l-1.86 3.22A11.4 11.4 0 0 0 12 8c-1.71 0-3.33.37-4.71 1.02L5.43 5.8a.5.5 0 0 0-.87.5L6.4 9.48A10.8 10.8 0 0 0 1 18h22a10.8 10.8 0 0 0-5.4-8.52zM7 15.25a1.25 1.25 0 1 1 0-2.5 1.25 1.25 0 0 1 0 2.5zm10 0a1.25 1.25 0 1 1 0-2.5 1.25 1.25 0 0 1 0 2.5z"/></svg>安卓版</div>
<div class="meta">${version}（${build}） · ${size} · ${build_time}</div>
<a class="install" href="$file">下载安卓安装包</a>
<ul class="notes">
$(printf '%s\n' "$notes" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g' -e 's|.*|<li>&</li>|')
</ul>
<div class="note">
下载后打开安装包，按提示允许浏览器安装应用。装好以后 App 里会提示新版本，不用再来这里。
</div>
<p class="other">iPhone 请到 <a href="../ios/index.html">iPhone 安装页</a></p>
<script>
// iPhone、iPad 打开了这一页（iPadOS 的 Safari 自称 Macintosh，靠触摸点数认出来）：顶上提示去 iPhone 安装页
const ua = navigator.userAgent;
if (/iPhone|iPad|iPod/.test(ua) || (/Macintosh/.test(ua) && navigator.maxTouchPoints > 1)) document.getElementById("wrong").style.display = "block";
</script>
</body>
</html>
EOF

printf '%s\n' "$notes" | jq -R . | jq -s \
	--argjson notes_en "$(printf '%s\n' "$notes_en" | jq -R . | jq -s 'map(select(. != ""))')" \
	--arg version "$version" --argjson build "$build" --arg size "$size" --arg install "$base/$file" \
	'{version: $version, build: $build, size: $size, notes: map(select(. != "")), notes_en: $notes_en, install: $install}' >"$out/latest.json"

if [ "$no_upload" -eq 1 ]; then
	echo "已构建并核验 ${version}（${build}），已跳过上传（--no-upload）：$out/Posse.apk"
	exit 0
fi

if [ "$r2_mode" = "s3" ]; then
	# 先传包和图标，barrier 确认落桶后再传下载页和清单
	{
		printf 'put\t%s/%s\t%s/Posse.apk\tapplication/vnd.android.package-archive\n' "$prefix" "$file" "$out"
		printf 'put\t%s/icon-512.png\t%s/icon-512.png\timage/png\tno-cache\n' "$prefix" "$out"
		printf 'barrier\n'
		printf 'put\t%s/index.html\t%s/index.html\ttext/html; charset=utf-8\tno-cache\n' "$prefix" "$out"
		printf 'put\t%s/latest.json\t%s/latest.json\tapplication/json\tno-cache\n' "$prefix" "$out"
	} | "$r2upload_bin" --bucket "$bucket" --concurrency 4 --batch
else
	put() { # put <键> <文件> <类型> [缓存]
		wrangler r2 object put "$bucket/$prefix/$1" --file "$2" --content-type "$3" ${4:+--cache-control "$4"} --remote
	}
	# 先传包和图标，最后传下载页和清单
	put "$file" "$out/Posse.apk" application/vnd.android.package-archive
	put icon-512.png "$out/icon-512.png" image/png no-cache
	put index.html "$out/index.html" "text/html; charset=utf-8" no-cache
	put latest.json "$out/latest.json" application/json no-cache
fi

echo "已发布 ${version}（${build}）：$base/index.html"
