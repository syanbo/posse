#!/bin/sh
# Posse 开发验收统一入口：所有操作强制隔离在 build/dev/PosseDev.app 与 ~/.posse-dev，不触碰日常 ~/.posse。
set -eu

usage() {
	cat <<'EOF'
Usage: scripts/dev.sh <command> [args...]

Commands:
  build [--refresh-base]   Build and replace build/dev/PosseDev.app (incrementally installs official plugins)
  open  [--refresh-base]   Build, replace, and open PosseDev.app in background
  plugins                  Force-rebuild and install official dev plugins into ~/.posse-dev/plugins
  cli   <args...>          Run PosseDev.app CLI against ~/.posse-dev
  status                   Show ~/.posse-dev daemon status
  stop                     Quit PosseDev window and stop ~/.posse-dev daemon (closes dev terminals)
  clean [--reset-home] [--force-reset-worktrees]
                           Stop dev processes and prune idle PosseDev runtime copies;
                           --reset-home also deletes ~/.posse-dev and ~/posse-worktrees-dev
                           (refuses if worktrees exist unless --force-reset-worktrees is passed)
EOF
}

cmd=${1:-}
case "$cmd" in
"" | -h | --help | help)
	usage
	exit 0
	;;
esac

# 清除从日常 Posse 终端继承来的环境变量与日常 Posse Git Trace，保留用户自定义文件 trace
unset POSSE_SOCKET POSSE_TERMINAL_ID POSSE_WORKSPACE_ID
case "${GIT_TRACE2_EVENT:-}" in
af_unix:*"/.posse/"*) unset GIT_TRACE2_EVENT GIT_TRACE2_ENV_VARS ;;
esac

script_dir=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$script_dir/.." && pwd)
main=$(cd "$repo" && cd "$(git rev-parse --git-common-dir)/.." && pwd)
dev_dir=$main/build/dev
dev_app=$dev_dir/PosseDev.app
dev_bin=$dev_app/Contents/MacOS/Posse
dev_home=$HOME/.posse-dev
dev_worktrees=$HOME/posse-worktrees-dev
export POSSE_HOME="$dev_home"

acquire_dev_lock() {
	mkdir -p "$dev_dir"
	lock=$dev_dir/.lock
	until shlock -f "$lock" -p $$; do sleep 1; done
	trap 'rm -f "$lock"' EXIT
	trap 'exit 1' INT TERM
}

ensure_dev_bin() {
	if [ ! -x "$dev_bin" ]; then
		echo "未找到 ${dev_bin}：请先运行 scripts/dev.sh build" >&2
		exit 1
	fi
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

stop_dev() {
	pids=$(list_dev_window_pids)
	if [ -n "$pids" ]; then
		for pid in $pids; do
			kill -TERM "$pid" 2>/dev/null || true
		done
		i=0
		while [ -n "$(list_dev_window_pids)" ]; do
			if [ $i -ge 50 ]; then
				echo "Posse Dev 窗口未能在 10 秒内退出（可能有未保存文件）" >&2
				exit 1
			fi
			sleep 0.2
			i=$((i + 1))
		done
	fi
	if [ -x "$dev_bin" ]; then
		"$dev_bin" daemon stop
	elif [ -S "$dev_home/possed.sock" ]; then
		echo "未找到 ${dev_bin}，但检测到 ${dev_home}/possed.sock 存在；请先运行 scripts/dev.sh build 后再停止" >&2
		exit 1
	fi
}

clean_dev() {
	reset_home=0
	force_worktrees=0
	for arg in "$@"; do
		case "$arg" in
		-h | --help)
			usage
			exit 0
			;;
		--reset-home) reset_home=1 ;;
		--force-reset-worktrees) force_worktrees=1 ;;
		*)
			echo "未知参数：${arg}（用法：scripts/dev.sh clean [--reset-home] [--force-reset-worktrees]）" >&2
			exit 2
			;;
		esac
	done

	if [ "$reset_home" -eq 1 ]; then
		ensure_dev_bin
	fi

	acquire_dev_lock
	stop_dev

	# 通过受管 Go 回收器在 possed.lock + 包级 flock 下安全清理无引用副本，绝不绕过引用计数
	if [ -x "$dev_bin" ]; then
		"$dev_bin" daemon prune-runtimes
	fi

	if [ "$reset_home" -eq 1 ]; then
		if [ -d "$dev_worktrees" ] && [ "$force_worktrees" -eq 0 ]; then
			if ! existing=$(find "$dev_worktrees" -mindepth 1 -maxdepth 2 -type d); then
				echo "无法枚举 ${dev_worktrees}，已中止重置" >&2
				exit 1
			fi
			if [ -n "$existing" ]; then
				echo "拒绝重置 ${dev_home}：检测到以下开发 worktree 目录，可能含未提交代码：" >&2
				printf '%s\n' "$existing" >&2
				echo "请先清理或确认放弃后改用：scripts/dev.sh clean --reset-home --force-reset-worktrees" >&2
				exit 1
			fi
		fi
		rm -rf "$dev_home" "$dev_worktrees"
		echo "已重置 ${dev_home} 与 ${dev_worktrees}"
	fi
}

ensure_dev_plugins() {
	pdir=$dev_home/plugins
	stamp=$pdir/.dev-stamp
	arch=${GOARCH:-$(uname -m)}
	case "$arch" in
	arm64 | aarch64) arch=arm64 ;;
	x86_64 | amd64) arch=amd64 ;;
	esac
	sign_id=${POSSE_SIGN_IDENTITY:-}
	if [ -z "$sign_id" ] && [ -f "$repo/mygo.json" ]; then
		sign_id=$(plutil -extract macos.signingIdentity raw "$repo/mygo.json" 2>/dev/null || true)
	fi
	sign_id=${sign_id:--}
	want_stamp="${repo}|${arch}|${sign_id}"

	need=0
	if [ ! -f "$stamp" ] || [ "$(cat "$stamp" 2>/dev/null || true)" != "$want_stamp" ]; then
		need=1
	elif [ -L "$pdir/posse.ios" ] || [ -L "$pdir/posse.android" ]; then
		need=1
	elif [ ! -x "$pdir/posse.ios/bin/PossePluginIOS.app/Contents/MacOS/posse-plugin-ios" ] ||
		[ ! -x "$pdir/posse.android/bin/PossePluginAndroid.app/Contents/MacOS/posse-plugin-android" ]; then
		need=1
	elif [ -n "$(find "$repo/plugins" "$repo/internal/devicemedia" "$repo/internal/deviceocr" "$repo/internal/deviceui" "$repo/internal/plugin" "$repo/internal/procmem" "$repo/internal/spawn" "$repo/scripts/build-plugins.sh" "$repo/go.mod" "$repo/go.sum" "$repo/mygo.json" -newer "$stamp" -print -quit 2>/dev/null)" ]; then
		need=1
	fi

	if [ "$need" -eq 1 ]; then
		"$script_dir/build-plugins.sh" --dev-link "$dev_home"
	fi
}

case "$cmd" in
build)
	shift
	ensure_dev_plugins
	exec "$script_dir/dev-app.sh" "$@"
	;;
open)
	shift
	ensure_dev_plugins
	exec "$script_dir/dev-app.sh" --open "$@"
	;;
plugins)
	shift
	exec "$script_dir/build-plugins.sh" --dev-link "$dev_home" "$@"
	;;
cli)
	shift
	has_subcmd=0
	for arg in "$@"; do
		case "$arg" in
		--json) ;;
		*)
			has_subcmd=1
			break
			;;
		esac
	done
	if [ "$has_subcmd" -eq 0 ]; then
		echo "用法：scripts/dev.sh cli <subcommand> [args...]" >&2
		exit 2
	fi
	ensure_dev_bin
	exec "$dev_bin" "$@"
	;;
status)
	shift
	ensure_dev_bin
	exec "$dev_bin" daemon status "$@"
	;;
stop)
	shift
	for arg in "$@"; do
		case "$arg" in
		-h | --help)
			usage
			exit 0
			;;
		*)
			echo "未知参数：${arg}（用法：scripts/dev.sh stop）" >&2
			exit 2
			;;
		esac
	done
	acquire_dev_lock
	stop_dev
	;;
clean)
	shift
	clean_dev "$@"
	;;
*)
	echo "未知子命令：${cmd}" >&2
	usage >&2
	exit 2
	;;
esac
