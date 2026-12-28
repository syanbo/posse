#!/bin/sh
# 把工作区当前代码装进 build/dev/PosseDev.app，测屏幕录制、辅助功能这类按签名认的授权。
# 包 ID 和日常的 Posse 不同、证书相同：系统设置里给「Posse Dev」授权一次，之后每次重装都有效，
# 也不会和日常的 Posse.app 混成同一个 App。
# 新包在 PosseDev.app.new 里装好、签好再整个换上：正在运行的程序文件被原地改写，系统会按签名失效把进程杀掉。
# 只有一份：在 worktree 里跑也装到主仓库的 build/dev，换包前退出正在运行的 Posse Dev。--open 装完打开它。
set -eu

open_after=0
refresh_base=0
for arg in "$@"; do
	case "$arg" in
	--open) open_after=1 ;;
	--refresh-base) refresh_base=1 ;;
	-h | --help)
		echo "Usage: scripts/dev-app.sh [--open] [--refresh-base]"
		exit 0
		;;
	*)
		echo "未知参数：${arg}（用法：scripts/dev-app.sh [--open] [--refresh-base]）" >&2
		exit 2
		;;
	esac
done

# 仅剥离指向日常 ~/.posse 的 Posse Git Trace socket，保留用户自定义文件 trace
case "${GIT_TRACE2_EVENT:-}" in
af_unix:*"/.posse/"*) unset GIT_TRACE2_EVENT GIT_TRACE2_ENV_VARS ;;
esac

cd "$(dirname "$0")/.."
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
# 裁剪内置 Tailscale 构建标签（与 release.sh 共用 internal/tslink/tslink.go 的 BuildTagsDarwin，含 GOENV 合并）
. scripts/ts-tags.sh
posse_apply_ts_tags

main=$(cd "$(git rev-parse --git-common-dir)/.." && pwd)
# 基础包按本机架构取：Intel Mac 上是 darwin-amd64
arch=$(go env GOARCH)
case "$arch" in
arm64) macho_arch=arm64 ;;
amd64) macho_arch=x86_64 ;;
*)
	echo "不支持的 macOS 架构：$arch" >&2
	exit 1
	;;
esac
dir=$main/build/dev
dev=$dir/PosseDev.app
new=$dir/PosseDev.app.new
old=$dir/PosseDev.app.old
identity=${POSSE_SIGN_IDENTITY:-$(plutil -extract macos.signingIdentity raw mygo.json)}

valid_base() {
	cand=$1
	dylib="$cand/Contents/Resources/libghostty-vt.dylib"
	plist="$cand/Contents/Info.plist"
	[ -f "$dylib" ] && [ -f "$plist" ] || return 1
	bid=$(plutil -extract CFBundleIdentifier raw "$plist" 2>/dev/null || true)
	case "$bid" in
	com.dengbo.posse | com.dengbo.posse.dev) ;;
	*) return 1 ;;
	esac
	archs=$(lipo -archs "$dylib" 2>/dev/null || true)
	case " $archs " in
	*" $macho_arch "*) return 0 ;;
	*) return 1 ;;
	esac
}

list_dev_window_pids() {
	ps -eo pid=,args= | awk '
		{
			pid = $1
			$1 = ""
			sub(/^[ \t]+/, "", $0)
			if ($0 ~ /^[^ \t]+\/PosseDev\.app\/Contents\/MacOS\/Posse([ \t]*$|[ \t]+app([ \t]|$)|[ \t]+-psn_)/) {
				print pid
			}
		}
	'
}

mkdir -p "$dir"
# 几个 agent 同时装或 dev.sh stop/clean 并发时排队，免得互相删掉装了一半的包
# shlock 记着持锁的 pid，脚本被杀后留下的锁下次自动作废
lock=$dir/.lock
until shlock -f "$lock" -p $$; do sleep 1; done
trap 'rm -f "$lock"' EXIT
trap 'exit 1' INT TERM

# 若上次在 mv dev -> old 与 mv new -> dev 之间中断，先恢复上一次可用包
if [ ! -d "$dev" ] && valid_base "$old"; then
	mv "$old" "$dev"
fi
rm -rf "$new" "$old"

# 日常增量直接复用已有的 PosseDev.app 当壳子（图标、Assets.car、libghostty），不碰正式包；
# 仅首次缺失或传 --refresh-base 时从正式安装版或仓库打包产物拉取一次新壳子。
base=
if [ "$refresh_base" -eq 0 ] && valid_base "$dev"; then
	base=$dev
else
	for candidate in \
		/Applications/Posse.app \
		"$HOME/Applications/Posse.app" \
		"$main/build/darwin-$arch/Posse.app"; do
		if valid_base "$candidate"; then
			base=$candidate
			break
		fi
	done
fi
if [ -z "$base" ]; then
	echo "找不到可用的 ${arch} 底包（用于复制图标和 libghostty）：请先安装 /Applications/Posse.app，或运行 . scripts/ts-tags.sh && posse_apply_ts_tags && go tool mygo build -platform darwin/${arch} -skip-dmg" >&2
	exit 1
fi

ditto "$base" "$new"
# 删掉复制来的程序再编译，新文件和日常包里的不是同一个
rm -f "$new/Contents/MacOS/Posse"
go build -o "$new/Contents/MacOS/Posse" ./cmd/posse
# Android 工具已迁入官方外置插件 posse.android，清理旧底包可能残留的内置目录。
rm -rf "$new/Contents/Resources/android"

plist=$new/Contents/Info.plist
plutil -replace CFBundleIdentifier -string com.dengbo.posse.dev "$plist"
plutil -replace CFBundleName -string PosseDev "$plist"
plutil -replace CFBundleDisplayName -string "Posse Dev" "$plist"
# 开发包隔离使用 posse-dev://，避免抢占日常 Posse.app 的 posse:// 注册；整块写入兼容旧增量底包缺键场景
plutil -replace CFBundleURLTypes -json '[{"CFBundleURLName":"com.dengbo.posse.dev","CFBundleURLSchemes":["posse-dev"]}]' "$plist"
plutil -replace CFBundleDocumentTypes -json '[{"CFBundleTypeName":"Folder","CFBundleTypeRole":"Viewer","LSHandlerRank":"Alternate","LSItemContentTypes":["public.folder"]},{"CFBundleTypeName":"File","CFBundleTypeRole":"Editor","LSHandlerRank":"Alternate","LSItemContentTypes":["public.item"]}]' "$plist"
# 与 mygo.json 同步摄像头/麦克风权限说明，确保从 Posse Dev 终端拉起的音视频开发应用能正常向系统申请 TCC 授权
for key in NSCameraUsageDescription NSMicrophoneUsageDescription; do
	desc=$(plutil -extract "macos.infoPlist.${key}" raw mygo.json 2>/dev/null || true)
	if [ -n "$desc" ]; then
		plutil -replace "$key" -string "$desc" "$plist"
	fi
done

entitlements=$(plutil -extract macos.entitlements raw mygo.json 2>/dev/null || true)
if [ -n "$entitlements" ] && [ ! -f "$entitlements" ]; then
	echo "找不到 mygo.json 指定的 entitlements 文件：$entitlements" >&2
	exit 1
fi

# 复制来的 dylib 是日常包打包时签的，证书换过团队后强化运行时不让加载，要一起重签
for lib in "$new"/Contents/Resources/*.dylib; do
	[ -f "$lib" ] || continue
	codesign --force --sign "$identity" --options runtime --timestamp=none "$lib"
done
if [ -n "$entitlements" ]; then
	codesign --force --sign "$identity" --options runtime --timestamp=none --entitlements "$entitlements" "$new"
else
	codesign --force --sign "$identity" --options runtime --timestamp=none "$new"
fi
codesign --verify --strict "$new"

# 只向精确匹配的 Posse Dev 窗口进程发送一次 SIGTERM（MyGo 收到第二次 TERM 会跳过保存直接退出）。
# 有未保存文件时等 10 秒还没退就不换包，免得 --open 叫起来的还是旧窗口。
pids=$(list_dev_window_pids)
if [ -n "$pids" ]; then
	for pid in $pids; do
		kill -TERM "$pid" 2>/dev/null || true
	done
	i=0
	while [ -n "$(list_dev_window_pids)" ]; do
		if [ $i -ge 50 ]; then
			rm -rf "$new"
			echo "Posse Dev 没有退出（可能有未保存的文件），没换包：处理后重跑" >&2
			exit 1
		fi
		sleep 0.2
		i=$((i + 1))
	done
fi

if [ -d "$dev" ]; then
	mv "$dev" "$old"
fi
mv "$new" "$dev"
rm -rf "$old"
if [ "$open_after" -eq 1 ]; then
	# -g + MYGO_DEV_BACKGROUND=1：在后台打开并抑制 MyGo 主动抢焦点，不把窗口叫到最前、不抢用户正在用的窗口
	open -g --env MYGO_DEV_BACKGROUND=1 "$dev"
fi
echo "$dev"
