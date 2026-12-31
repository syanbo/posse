#!/bin/sh
# 发布 Mac 版：打包、公证，把更新包、dmg 和清单传到 R2，装在「应用程序」里的 Posse 会自己更新
# （详见 docs/release.md 与 docs/features/ui.md）。
#
#   scripts/release.sh 0.2.0                  先在 CHANGELOG.md 写好 "## 0.2.0" 一节（可以不提交），脚本把版本号
#                                             写进 mygo.json 和 internal/buildinfo/version.go，连同 CHANGELOG.md 提交、打标签，再发布
#   scripts/release.sh                        发布 mygo.json 里现在的版本（上次打包或上传失败后重试，或补发缺失架构）
#   scripts/release.sh --arm64-only [ver]     只发 Apple Silicon 桌面版（跳过 Intel 与 Homebrew Cask，后续无参重跑可补全 Intel）
#   scripts/release.sh --force-plugins [ver]  强制重新编译并公证全部官方插件（默认无改动时复用已公证清单）
#   scripts/release.sh --force-server [ver]   强制重新编译并上传全部无头服务端（默认无改动时跳过）
#   scripts/release.sh --ci [ver]             CI 只读模式：不改版本号也不提交/打标，校验版本一致后发布（全部已就绪时幂等返回 0）
#   scripts/release.sh --skip-homebrew [ver]  跳过 Homebrew Cask 同步（供 CI 使用独立 token 单独执行）
#
# 打包输出到 build/release/<版本>，不碰日常在用的 build/darwin-arm64/Posse.app。
set -eu
cd "$(dirname "$0")/.."
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
export WRANGLER_SEND_METRICS=false
# 裁剪内置 Tailscale 构建标签：从 go env GOFLAGS 合并 BuildTagsDarwin，mygo build 再与 mygo_noinspector 合并
. scripts/ts-tags.sh
posse_apply_ts_tags

bucket=posse-updates
r2_concurrency="${POSSE_R2_CONCURRENCY:-6}"

bump=
ci_mode=0
if [ "${CI:-}" = "true" ] || [ "${POSSE_DESKTOP_CI:-0}" = "1" ]; then
	ci_mode=1
fi
skip_homebrew=0
if [ "${POSSE_SKIP_HOMEBREW:-0}" = "1" ]; then
	skip_homebrew=1
fi
force_plugins=0
force_server=0
arm64_only=0
while [ $# -gt 0 ]; do
	case "$1" in
	--ci)
		ci_mode=1
		shift
		;;
	--skip-homebrew)
		skip_homebrew=1
		shift
		;;
	--force-plugins)
		force_plugins=1
		shift
		;;
	--force-server)
		force_server=1
		shift
		;;
	--arm64-only)
		arm64_only=1
		shift
		;;
	-h | --help)
		sed -n '2,13p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	-*)
		echo "未知参数：$1" >&2
		exit 2
		;;
	*)
		if [ -n "$bump" ]; then
			echo "只能指定一个版本号：$1" >&2
			exit 2
		fi
		bump=$1
		shift
		;;
	esac
done

# 更新包的签名私钥只在发布时交给 mygo：mygo.json 里不写它，日常打包就不做更新包和增量包（要下载旧版逐个比较，慢）
# CI 可直接通过 MYGO_UPDATER_PRIVATE_KEY 传入私钥内容，无需落盘文件
if [ -n "${MYGO_UPDATER_PRIVATE_KEY:-}" ]; then
	key_content="$MYGO_UPDATER_PRIVATE_KEY"
else
	key="${POSSE_UPDATE_KEY_FILE:-$HOME/Library/Application Support/mygo/update-keys/mygo-update.key}"
	if [ ! -f "$key" ]; then
		echo "找不到更新包的签名私钥：${key}（或设置 MYGO_UPDATER_PRIVATE_KEY）" >&2
		exit 1
	fi
	key_content=$(cat "$key")
fi

# 可选加载本机 R2 S3 凭证文件（不入库）：配置后改走纯 Go 并发直传 + 服务端 CopyObject，省去重复上传 DMG 与 wrangler 启动耗时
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

# wrangler 模式下启动时解析一次缓存路径，避免每次上传冷启 npx --yes
resolve_wrangler_bin() {
	if command -v wrangler >/dev/null 2>&1; then
		command -v wrangler
		return 0
	fi
	for candidate in $(ls -t "$HOME"/.npm/_npx/*/node_modules/.bin/wrangler 2>/dev/null || true); do
		if [ -x "$candidate" ]; then
			printf '%s\n' "$candidate"
			return 0
		fi
	done
	return 1
}

WRANGLER_BIN=""
if [ "$r2_mode" = "wrangler" ]; then
	WRANGLER_BIN=$(resolve_wrangler_bin || true)
	if [ -z "$WRANGLER_BIN" ]; then
		npx --yes wrangler@4 --version >/dev/null 2>&1 || true
		WRANGLER_BIN=$(resolve_wrangler_bin || true)
	fi
fi
wrangler() {
	if [ -n "$WRANGLER_BIN" ]; then
		"$WRANGLER_BIN" "$@"
	else
		npx --yes wrangler@4 "$@"
	fi
}

current=$(plutil -extract version raw mygo.json)
url=$(plutil -extract updates.url raw mygo.json)
pubkey=$(plutil -extract updates.publicKey raw mygo.json)

if [ "$ci_mode" -eq 1 ]; then
	if [ -n "$bump" ]; then
		if ! echo "$bump" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'; then
			echo "版本号要写成 x.y.z：$bump" >&2
			exit 1
		fi
		if [ "$bump" != "$current" ]; then
			echo "CI 模式要求 mygo.json 版本（${current}）与目标版本（${bump}）一致，请先更新并提交再打 tag" >&2
			exit 1
		fi
	fi
	# CI 只读校验，不改版本号也不做本地 commit/tag
	bump=
	version=$current
	if ! grep -q "^const Version = \"$version\"\$" internal/buildinfo/version.go; then
		echo "internal/buildinfo/version.go 的 Version 和 mygo.json 的 $version 不一致" >&2
		exit 1
	fi
	if git rev-parse -q --verify "refs/tags/v$version" >/dev/null 2>&1; then
		if [ "$(git rev-parse "refs/tags/v$version^{commit}")" != "$(git rev-parse HEAD)" ]; then
			echo "当前 HEAD 与标签 v$version 不一致，禁止用不同代码补发同一版本" >&2
			exit 1
		fi
	fi
elif [ -n "$bump" ]; then
	if ! echo "$bump" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'; then
		echo "版本号要写成 x.y.z：$bump" >&2
		exit 1
	fi
	if [ "$(printf '%s\n%s\n' "$current" "$bump" | sort -V | tail -1)" != "$bump" ] || [ "$bump" = "$current" ]; then
		echo "$bump 要比现在的 $current 新" >&2
		exit 1
	fi
	# 只允许 CHANGELOG.md 没提交：它和版本号放在同一个提交里
	if [ -n "$(git status --porcelain | grep -v ' CHANGELOG.md$' || true)" ]; then
		echo "除了 CHANGELOG.md 还有未提交的改动，先提交再发布" >&2
		exit 1
	fi
	version=$bump
else
	if [ -n "$(git status --porcelain)" ]; then
		echo "工作区有未提交的改动，先提交再发布" >&2
		exit 1
	fi
	version=$current
	if ! grep -q "^const Version = \"$version\"\$" internal/buildinfo/version.go; then
		echo "internal/buildinfo/version.go 的 Version 和 mygo.json 的 $version 不一致" >&2
		exit 1
	fi
	if git rev-parse -q --verify "refs/tags/v$version" >/dev/null 2>&1; then
		if [ "$(git rev-parse "refs/tags/v$version^{commit}")" != "$(git rev-parse HEAD)" ]; then
			echo "当前 HEAD 与标签 v$version 不一致，禁止用不同代码补发同一版本" >&2
			exit 1
		fi
	fi
fi
if ! grep -q "^## $version\$" CHANGELOG.md; then
	echo "CHANGELOG.md 里没有 \"## $version\" 一节：它是更新时显示的更新内容" >&2
	exit 1
fi

work_dir=$(mktemp -d "${TMPDIR:-/tmp}/posse-release.XXXXXX")
trap 'rm -rf "$work_dir"' EXIT
mkdir -p "$work_dir/preflight" "$work_dir/bin" "$work_dir/r2"

# 预编译清单元工具与 S3 上传器，避免并发阶段反复 go run 产生编译调度开销
servermanifest_bin="$work_dir/bin/servermanifest"
pluginmanifest_bin="$work_dir/bin/pluginmanifest"
r2upload_bin="$work_dir/bin/r2upload"
go build -o "$servermanifest_bin" ./tools/servermanifest &
sm_build_pid=$!
go build -o "$pluginmanifest_bin" ./tools/pluginmanifest &
pm_build_pid=$!
r2_build_pid=""
if [ "$r2_mode" = "s3" ]; then
	go build -o "$r2upload_bin" ./tools/r2upload &
	r2_build_pid=$!
fi

desktop_check_archs="arm64 amd64"
if [ "$arm64_only" -eq 1 ]; then
	desktop_check_archs="arm64"
fi

# 并发拉取桌面端与无头服务端线上清单，同时核验 R2 登录态
preflight_pids=""
for arch in $desktop_check_archs; do
	(
		code=$(curl -sS -o "$work_dir/preflight/desktop-$arch.json" -w '%{http_code}' "$url/update-darwin-$arch.json" || true)
		printf '%s\n' "$code" >"$work_dir/preflight/desktop-$arch.code"
	) &
	preflight_pids="${preflight_pids:+$preflight_pids }$!"
done
for target in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64; do
	os_t=${target%/*}
	arch=${target#*/}
	(
		code=$(curl -sS -o "$work_dir/preflight/server-$os_t-$arch.json" -w '%{http_code}' "$url/server/server-$os_t-$arch.json" || true)
		printf '%s\n' "$code" >"$work_dir/preflight/server-$os_t-$arch.code"
	) &
	preflight_pids="${preflight_pids:+$preflight_pids }$!"
done

whoami_pid=""
if [ "$r2_mode" = "wrangler" ]; then
	wrangler whoami >/dev/null 2>&1 &
	whoami_pid=$!
fi

for pid in $preflight_pids; do
	wait "$pid" || true
done
wait "$sm_build_pid"
wait "$pm_build_pid"
if [ -n "$r2_build_pid" ]; then
	wait "$r2_build_pid"
	if ! "$r2upload_bin" --bucket "$bucket" --check; then
		echo "R2 S3 凭证校验失败，请检查 $r2_env 或 R2_* 环境变量" >&2
		exit 1
	fi
fi

# 检测无头服务端某目标平台自线上已发布 tag 以来是否存在代码/构建脚本改动（排除纯版本号文件 internal/buildinfo/version.go）
server_target_unchanged() {
	os_t="$1"
	arch="$2"
	prev_ver="$3"
	archive_url="$4"
	if [ "$force_server" -eq 1 ] || [ -z "$prev_ver" ] || [ -z "$archive_url" ]; then
		return 1
	fi
	prev_tag="v$prev_ver"
	if ! git rev-parse -q --verify "refs/tags/$prev_tag" >/dev/null 2>&1; then
		return 1
	fi
	acode=$(curl -sS -o /dev/null -w '%{http_code}' -I "$archive_url" || true)
	if [ "$acode" != "200" ]; then
		return 1
	fi
	if [ "$os_t" = "darwin" ]; then
		ts_tags=$(posse_ts_tags_darwin)
	else
		ts_tags=$(posse_ts_tags_linux)
	fi
	dep_paths=$(CGO_ENABLED=0 GOOS="$os_t" GOARCH="$arch" go list -tags "${ts_tags},headless" -f '{{join .Deps "\n"}}' ./cmd/posse 2>/dev/null | awk '/^posse\// { sub(/^posse\//, ""); print }' | sort -u) || return 1
	if [ -z "$dep_paths" ]; then
		return 1
	fi
	if git diff --quiet "$prev_tag..HEAD" -- cmd/posse scripts/build-server.sh third_party/mygo/plugins/terminal/mygo-plugin.json $dep_paths ':!internal/buildinfo/version.go'; then
		return 0
	fi
	return 1
}

# Apple 芯片和 Intel 各一个包、各一份清单（桌面端 + 无头服务端分别校验，清单最后传）。
# 线上清单已是这个版本的平台在重试时跳过，不重新打包覆盖清单签过的文件，只补没发完的平台。
archs=
server_targets=
for arch in $desktop_check_archs; do
	manifest="$work_dir/preflight/desktop-$arch.json"
	code=$(cat "$work_dir/preflight/desktop-$arch.code" 2>/dev/null || true)
	# 只有 404 算没发布过：网络出错时当成没发布，会把已发布的平台重新打包、覆盖清单签过的文件
	case $code in
	200) published=$(plutil -extract version raw "$manifest") ;;
	404) published= ;;
	*)
		echo "读不到线上的 update-darwin-$arch.json（HTTP ${code}）" >&2
		exit 1
		;;
	esac
	if [ -n "$published" ]; then
		newest=$(printf '%s\n%s\n' "$published" "$version" | sort -V | tail -1)
		if [ "$newest" != "$version" ] || { [ "$published" = "$version" ] && [ -n "$bump" ]; }; then
			echo "darwin-$arch 线上已经是 ${published}，$version 要比它新" >&2
			exit 1
		fi
		if [ "$published" = "$version" ]; then
			echo "darwin-$arch 桌面版已经发布了 ${version}，跳过"
		else
			archs="$archs $arch"
		fi
	else
		archs="$archs $arch"
	fi
done

for target in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64; do
	os_t=${target%/*}
	arch=${target#*/}
	manifest="$work_dir/preflight/server-$os_t-$arch.json"
	scode=$(cat "$work_dir/preflight/server-$os_t-$arch.code" 2>/dev/null || true)
	case $scode in
	200)
		verified=$("$servermanifest_bin" --verify --manifest "$manifest" --os "$os_t" --arch "$arch" --base-url "$url/server" --public-key "$pubkey") || {
			echo "线上 server/server-$os_t-$arch.json 签名或格式无效，拒绝跳过" >&2
			exit 1
		}
		spublished=$(printf '%s\n' "$verified" | awk -F '\t' '{print $1}')
		sarchive_url=$(printf '%s\n' "$verified" | awk -F '\t' '{print $3}')
		;;
	404)
		spublished=
		sarchive_url=
		;;
	*)
		echo "读不到线上的 server/server-$os_t-$arch.json（HTTP ${scode}）" >&2
		exit 1
		;;
	esac
	if [ -n "$spublished" ]; then
		snewest=$(printf '%s\n%s\n' "$spublished" "$version" | sort -V | tail -1)
		if [ "$snewest" != "$version" ] || { [ "$spublished" = "$version" ] && [ -n "$bump" ]; }; then
			echo "无头服务端 $os_t-$arch 线上已经是 ${spublished}，$version 要比它新" >&2
			exit 1
		fi
		if [ "$spublished" = "$version" ]; then
			# 清单已验签且同版本，再严格核对归档对象 HTTP 状态：仅 200 跳过，仅明确 404 补传，其余 5xx/超时一律报错不覆盖
			acode=$(curl -sS -o /dev/null -w '%{http_code}' -I "$sarchive_url" || true)
			case $acode in
			200)
				echo "无头服务端 ${os_t}-${arch} 已经发布了 ${version}，跳过"
				;;
			404)
				echo "无头服务端 ${os_t}-${arch} 清单已为 ${version} 但归档缺失（404: ${sarchive_url}），重新补发" >&2
				server_targets="$server_targets $target"
				;;
			*)
				echo "无法确认无头服务端 ${os_t}-${arch} 归档可达性（HTTP ${acode}: ${sarchive_url}），拒绝覆盖已发布版本" >&2
				exit 1
				;;
			esac
		elif server_target_unchanged "$os_t" "$arch" "$spublished" "$sarchive_url"; then
			echo "无头服务端 ${os_t}-${arch} 相对 v${spublished} 无代码改动，保留线上 ${spublished}"
		else
			server_targets="$server_targets $target"
		fi
	else
		server_targets="$server_targets $target"
	fi
done

out=build/release/$version
need_plugins=0
if [ -n "$archs" ] || [ "$force_plugins" -eq 1 ] || [ ! -f "$out/plugins/posse.android-manifest.json" ] || [ ! -f "$out/plugins/posse.ios-manifest.json" ]; then
	need_plugins=1
fi
if [ -z "$archs" ] && [ -z "$server_targets" ] && [ "$need_plugins" -eq 0 ]; then
	if [ "$ci_mode" -eq 1 ]; then
		echo "$version 所有平台桌面版、无头服务端与官方插件均已就绪，跳过构建"
		exit 0
	fi
	echo "$version 所有平台桌面版、无头服务端与官方插件均已就绪" >&2
	exit 1
fi
if [ -n "$whoami_pid" ] && ! wait "$whoami_pid"; then
	echo "wrangler 没有登录：先运行 npx wrangler login（或配置 $r2_env 使用 S3 直传）" >&2
	exit 1
fi

if [ -n "$bump" ]; then
	sed -i '' "s/^  \"version\": \"$current\",\$/  \"version\": \"$version\",/" mygo.json
	sed -i '' "s/^const Version = \"$current\"\$/const Version = \"$version\"/" internal/buildinfo/version.go
	if [ "$(plutil -extract version raw mygo.json)" != "$version" ] || ! grep -q "^const Version = \"$version\"\$" internal/buildinfo/version.go; then
		echo "改版本号失败，检查 mygo.json 和 internal/buildinfo/version.go" >&2
		exit 1
	fi
	git add mygo.json internal/buildinfo/version.go CHANGELOG.md
	git commit -q -m "chore(release): 发布 $version"
	git tag "v$version"
	echo "已提交并打标签 v$version"
fi

put() { # put <键> <文件> <类型> [缓存]
	wrangler r2 object put "$bucket/$1" --file "$2" --content-type "$3" ${4:+--cache-control "$4"} --remote
}

put_pids=""
put_fail_file="$work_dir/r2/failed"
put_bg() { # put_bg <键> <文件> <类型> [缓存]
	while [ -n "$put_pids" ] && [ "$(printf '%s\n' $put_pids | wc -l | tr -d ' ')" -ge "$r2_concurrency" ]; do
		first_pid=${put_pids%% *}
		if ! wait "$first_pid"; then
			echo "$first_pid" >>"$put_fail_file"
		fi
		case "$put_pids" in
		*" "*) put_pids=${put_pids#* } ;;
		*) put_pids="" ;;
		esac
	done
	(
		if ! put "$@"; then
			echo "R2 上传失败：$1" >&2
			exit 1
		fi
	) &
	put_pids="${put_pids:+$put_pids }$!"
}
put_wait_all() {
	rc=0
	for pid in $put_pids; do
		if ! wait "$pid"; then
			rc=1
		fi
	done
	put_pids=""
	if [ -s "$put_fail_file" ]; then
		rc=1
		rm -f "$put_fail_file"
	fi
	return "$rc"
}

run_desktop_lane() {
	scripts/android-tools.sh verify
	# 只清这次要重打的平台：重试时已发布平台的 dmg 还要留给 scripts/github-release.sh
	for arch in $archs; do
		rm -rf "$out/darwin-$arch"
	done
	# 更新清单的地址按平台写进包里，已装的 arm64 版照旧读 update-darwin-arm64.json
	platforms=$(for arch in $archs; do printf 'darwin/%s,' "$arch"; done)
	MYGO_UPDATER_PRIVATE_KEY="$key_content" go tool mygo build -platform "${platforms%,}" -o "$out"

	if [ "$r2_mode" = "s3" ]; then
		batch_file="$work_dir/r2/desktop.tsv"
		: >"$batch_file"
		for arch in $archs; do
			dir=$out/darwin-$arch
			for f in "$dir"/*.tar.gz; do
				printf 'put\t%s\t%s\tapplication/gzip\n' "$(basename "$f")" "$f" >>"$batch_file"
			done
			for f in "$dir"/*; do
				case $f in *.tar.gz | *.json | *.dmg | *.app | *.sh) continue ;; esac
				printf 'put\t%s\t%s\tapplication/octet-stream\n' "$(basename "$f")" "$f" >>"$batch_file"
			done
			dmg=$(ls "$dir"/*.dmg)
			printf 'put\tPosse-%s-%s.dmg\t%s\tapplication/x-apple-diskimage\n' "$version" "$arch" "$dmg" >>"$batch_file"
		done
		set -- $archs
		printf 'put\tinstall.sh\t%s\tapplication/octet-stream\n' "$out/darwin-$1/install.sh" >>"$batch_file"
		printf 'barrier\n' >>"$batch_file"
		# S3 服务端 CopyObject 秒级写 Posse.dmg / Posse-Intel.dmg，免除重复上行 ~46 MB
		for arch in $archs; do
			case $arch in
			arm64) printf 'copy\tPosse.dmg\tPosse-%s-arm64.dmg\tapplication/x-apple-diskimage\tno-cache\n' "$version" >>"$batch_file" ;;
			amd64) printf 'copy\tPosse-Intel.dmg\tPosse-%s-amd64.dmg\tapplication/x-apple-diskimage\tno-cache\n' "$version" >>"$batch_file" ;;
			esac
		done
		printf 'barrier\n' >>"$batch_file"
		for arch in $archs; do
			printf 'put\tupdate-darwin-%s.json\t%s\tapplication/json\tno-cache\n' "$arch" "$out/darwin-$arch/update-darwin-$arch.json" >>"$batch_file"
		done
		"$r2upload_bin" --bucket "$bucket" --concurrency "$r2_concurrency" --batch <"$batch_file"
	else
		# 先并发上传清单指向的全部资产，全部落桶后再传清单：客户端看到新清单时，要下载的文件一定已经在了
		for arch in $archs; do
			dir=$out/darwin-$arch
			for f in "$dir"/*.tar.gz; do
				put_bg "$(basename "$f")" "$f" application/gzip
			done
			for f in "$dir"/*; do
				case $f in *.tar.gz | *.json | *.dmg | *.app | *.sh) continue ;; esac
				put_bg "$(basename "$f")" "$f" application/octet-stream
			done
		done
		for arch in $archs; do
			dmg=$(ls "$out/darwin-$arch"/*.dmg)
			put_bg "Posse-$version-$arch.dmg" "$dmg" application/x-apple-diskimage
			case $arch in
			arm64) put_bg Posse.dmg "$dmg" application/x-apple-diskimage no-cache ;;
			amd64) put_bg Posse-Intel.dmg "$dmg" application/x-apple-diskimage no-cache ;;
			esac
		done
		# install.sh 只由 mygo.json 生成，各平台的一样；它按本机架构读清单
		set -- $archs
		put_bg install.sh "$out/darwin-$1/install.sh" application/octet-stream
		put_wait_all

		for arch in $archs; do
			put_bg "update-darwin-$arch.json" "$out/darwin-$arch/update-darwin-$arch.json" application/json no-cache
		done
		put_wait_all
	fi

	for arch in $archs; do
		# 裸 .app 已打进 dmg 和 tar.gz 且当前架构清单已上传，立刻清理避免分架构重试遗留或污染 Spotlight
		rm -rf "$out/darwin-$arch/Posse.app" || echo "警告：清理 $out/darwin-$arch/Posse.app 失败" >&2
	done
}

upload_server_artifacts() {
	archive_name="$1"
	archive="$2"
	os_t="$3"
	arch="$4"
	smanifest="$5"
	if [ "$r2_mode" = "s3" ]; then
		printf 'put\tserver/%s\t%s\tapplication/gzip\nbarrier\nput\tserver/server-%s-%s.json\t%s\tapplication/json\tno-cache\n' \
			"$archive_name" "$archive" "$os_t" "$arch" "$smanifest" |
			"$r2upload_bin" --bucket "$bucket" --concurrency 1 --batch
	else
		put "server/$archive_name" "$archive" application/gzip &&
			put "server/server-$os_t-$arch.json" "$smanifest" application/json no-cache
	fi
}

publish_server_target() {
	os_t="$1"
	arch="$2"
	commit="$3"
	server_out="$4"
	work=$(mktemp -d "${TMPDIR:-/tmp}/posse-release-server.XXXXXX")
	archive_name="posse-server-$version-$os_t-$arch.tar.gz"
	archive="$work/$archive_name"
	smanifest="$work/server-$os_t-$arch.json"
	sign_flag=""
	if [ "$os_t" = "darwin" ]; then
		sign_flag="--require-signing"
	fi
	if scripts/build-server.sh $sign_flag --os "$os_t" --arch "$arch" --version "$version" --commit "$commit" --out "$work" &&
		MYGO_UPDATER_PRIVATE_KEY="$key_content" "$servermanifest_bin" \
			--archive "$archive" \
			--os "$os_t" \
			--arch "$arch" \
			--version "$version" \
			--commit "$commit" \
			--url "$url/server/$archive_name" \
			--public-key "$pubkey" \
			--out "$smanifest" &&
		upload_server_artifacts "$archive_name" "$archive" "$os_t" "$arch" "$smanifest"; then
		cp -f "$archive" "${archive}.sha256" "$smanifest" "$server_out/"
		rm -rf "$work"
		return 0
	fi
	rm -rf "$work"
	return 1
}

run_server_lane() {
	commit=$(git rev-parse --short=7 HEAD)
	server_out="$out/server"
	mkdir -p "$server_out"
	server_failed=0
	if [ "$ci_mode" -eq 1 ]; then
		# CI Mac 仅 3 vCPU / 7 GB RAM：无头服务端改为串行构建，复享热 GOCACHE 且避免多编译器争抢内存触发 swap
		for target in $server_targets; do
			os_t=${target%/*}
			arch=${target#*/}
			if ! publish_server_target "$os_t" "$arch" "$commit" "$server_out"; then
				echo "无头服务端 $os_t-$arch 发布失败" >&2
				server_failed=1
			fi
		done
	else
		srv_pids=""
		for target in $server_targets; do
			os_t=${target%/*}
			arch=${target#*/}
			(
				if ! publish_server_target "$os_t" "$arch" "$commit" "$server_out"; then
					echo "无头服务端 $os_t-$arch 发布失败" >&2
					exit 1
				fi
			) &
			srv_pids="${srv_pids:+$srv_pids }$!"
		done
		for pid in $srv_pids; do
			if ! wait "$pid"; then
				server_failed=1
			fi
		done
	fi
	if [ "$server_failed" -ne 0 ]; then
		echo "部分无头服务端平台发布失败，请修复后不带参数重跑 scripts/release.sh 补发" >&2
		return 1
	fi
}

# 若线上最新 Release 的官方插件签名清单与当前版本一致、验签通过、双架构 zip 可达且插件源码及仓内依赖自该 tag 起无改动，
# 直接复用该已公证清单，免除无意义的重复编译与 4 次 Apple 公证。
try_reuse_plugin_manifest() {
	pid="$1"
	pdir_name="$2"
	pver="$3"
	plugins_out="$4"
	if [ "$force_plugins" -eq 1 ]; then
		return 1
	fi
	tmp_manifest="$work_dir/${pid}-latest-manifest.json"
	mcode=$(curl -sSL -o "$tmp_manifest" -w '%{http_code}' "https://github.com/syanbo/posse/releases/latest/download/${pid}-manifest.json" || true)
	if [ "$mcode" != "200" ]; then
		return 1
	fi
	asset_urls=$("$pluginmanifest_bin" --verify --manifest "$tmp_manifest" --id "$pid" --version "$pver" --public-key "$pubkey" 2>/dev/null) || return 1
	prev_tag=""
	for asset_url in $asset_urls; do
		ucode=$(curl -sSL -o /dev/null -w '%{http_code}' -I "$asset_url" || true)
		if [ "$ucode" != "200" ]; then
			return 1
		fi
		tag=$(printf '%s\n' "$asset_url" | sed -n 's#^https://github\.com/syanbo/posse/releases/download/\([^/]*\)/.*#\1#p')
		if [ -z "$tag" ]; then
			return 1
		fi
		if [ -z "$prev_tag" ]; then
			prev_tag="$tag"
		elif [ "$prev_tag" != "$tag" ]; then
			return 1
		fi
	done
	if [ -z "$prev_tag" ] || ! git rev-parse -q --verify "refs/tags/$prev_tag" >/dev/null 2>&1; then
		return 1
	fi
	dep_paths=$(go list -f '{{join .Deps "\n"}}' "./plugins/$pdir_name/cmd/posse-plugin-$pdir_name" 2>/dev/null | awk '/^posse\// { sub(/^posse\//, ""); print }' | sort -u) || return 1
	# 核对插件目录、构建脚本及其依赖的全部仓内包自 prev_tag 以来无任何改动
	if ! git diff --quiet "$prev_tag..HEAD" -- "plugins/$pdir_name" scripts/build-plugins.sh $dep_paths; then
		return 1
	fi
	rm -f "$plugins_out/${pid}-darwin-"*.zip "$plugins_out/${pid}-darwin-"*.zip.sha256
	cp -f "$tmp_manifest" "$plugins_out/${pid}-manifest.json"
	echo "官方插件 ${pid} ${pver} 相对 ${prev_tag} 无改动，复用已公证清单"
	return 0
}

run_plugins_lane() {
	sign_id=$(plutil -extract macos.signingIdentity raw mygo.json)
	notarize_profile=$(plutil -extract macos.notarize.keychainProfile raw mygo.json 2>/dev/null || true)
	plugins_out="$out/plugins"
	mkdir -p "$plugins_out"

	rebuild_plugins=""
	for pid in posse.android posse.ios; do
		pdir_name=${pid#posse.}
		pver=$(plutil -extract version raw "plugins/$pdir_name/plugin.json")
		if ! try_reuse_plugin_manifest "$pid" "$pdir_name" "$pver" "$plugins_out"; then
			rebuild_plugins="${rebuild_plugins:+$rebuild_plugins }$pid"
		fi
	done
	if [ -z "$rebuild_plugins" ]; then
		return 0
	fi

	# 仅对有改动的插件执行双架构并发构建与并发 Apple 公证
	arch_pids=""
	for parch in arm64 amd64; do
		(
			set -- --arch "$parch" --sign "$sign_id" --release "$plugins_out"
			if [ -n "$notarize_profile" ]; then
				set -- "$@" --notarize "$notarize_profile"
			fi
			for pid in $rebuild_plugins; do
				set -- "$@" --only "$pid"
			done
			scripts/build-plugins.sh "$@"
		) &
		arch_pids="${arch_pids:+$arch_pids }$!"
	done
	plugin_failed=0
	for pid in $arch_pids; do
		if ! wait "$pid"; then
			plugin_failed=1
		fi
	done
	if [ "$plugin_failed" -ne 0 ]; then
		return 1
	fi

	plugin_dl_base="https://github.com/syanbo/posse/releases/download/v$version"
	for pid in $rebuild_plugins; do
		pdir_name=${pid#posse.}
		pver=$(plutil -extract version raw "plugins/$pdir_name/plugin.json")
		MYGO_UPDATER_PRIVATE_KEY="$key_content" "$pluginmanifest_bin" \
			--id "$pid" \
			--version "$pver" \
			--base-url "$plugin_dl_base" \
			--public-key "$pubkey" \
			--asset "darwin-arm64=$plugins_out/${pid}-darwin-arm64.zip" \
			--asset "darwin-amd64=$plugins_out/${pid}-darwin-amd64.zip" \
			--out "$plugins_out/${pid}-manifest.json"
	done
}

lane_failed=0
desktop_ok=1
if [ "$ci_mode" -eq 1 ]; then
	# CI Mac 仅 3 vCPU / 7 GB RAM：三条链路并发会同时拉起 10 个 Go 编译器把内存打爆 swap（曾拖到 38 分钟）；
	# CI 下按「插件 → 无头服务端 → 桌面端」顺序执行，前序链路预热 GOCACHE，整机不 swap 反而提速 3~4 倍。
	if [ "$need_plugins" -eq 1 ]; then
		if ! run_plugins_lane; then
			echo "官方插件构建或公证失败" >&2
			lane_failed=1
		fi
	fi
	if [ -n "$server_targets" ]; then
		if ! run_server_lane; then
			lane_failed=1
		fi
	fi
	if [ -n "$archs" ]; then
		if ! run_desktop_lane; then
			echo "桌面端构建或上传失败" >&2
			desktop_ok=0
			lane_failed=1
		fi
	fi
else
	# 本机高配 Mac：桌面端、无头服务端、官方插件三条链路彼此独立，全并发执行
	desktop_pid=""
	server_pid=""
	plugins_pid=""
	if [ -n "$archs" ]; then
		run_desktop_lane &
		desktop_pid=$!
	fi
	if [ "$need_plugins" -eq 1 ]; then
		run_plugins_lane &
		plugins_pid=$!
	fi
	if [ -n "$server_targets" ]; then
		run_server_lane &
		server_pid=$!
	fi

	if [ -n "$desktop_pid" ]; then
		if ! wait "$desktop_pid"; then
			echo "桌面端构建或上传失败" >&2
			desktop_ok=0
			lane_failed=1
		fi
	fi
	if [ -n "$server_pid" ]; then
		if ! wait "$server_pid"; then
			lane_failed=1
		fi
	fi
	if [ -n "$plugins_pid" ]; then
		if ! wait "$plugins_pid"; then
			echo "官方插件构建或公证失败" >&2
			lane_failed=1
		fi
	fi
fi
if [ "$lane_failed" -ne 0 ]; then
	exit 1
fi

if [ -n "$archs" ] && [ "$desktop_ok" -eq 1 ] && [ "$skip_homebrew" -eq 0 ]; then
	if [ "$arm64_only" -eq 1 ]; then
		echo "本次为 --arm64-only 发布，跳过 Homebrew Cask 同步（补全 Intel 后再运行：scripts/release.sh && scripts/homebrew-cask.sh ${version}）"
	elif ! scripts/homebrew-cask.sh "$version"; then
		echo "Homebrew Cask 同步失败，可稍后补跑：scripts/homebrew-cask.sh $version" >&2
	fi
fi

if [ "$r2_mode" = "wrangler" ]; then
	echo "提示：配置 \"$r2_env\"（R2_ACCOUNT_ID / R2_ACCESS_KEY_ID / R2_SECRET_ACCESS_KEY）可启用 Go S3 直传与 CopyObject，省去重复上传 DMG"
fi

if [ "$arm64_only" -eq 1 ]; then
	echo "已发布 ${version}（仅 Apple Silicon）：$url/Posse.dmg"
	echo "推送提交和标签，再发 GitHub Release：git push && git push origin v$version && scripts/github-release.sh --arm64-only"
else
	echo "已发布 ${version}：$url/Posse.dmg（Intel：$url/Posse-Intel.dmg）"
	echo "推送提交和标签，再发 GitHub Release：git push && git push origin v$version && scripts/github-release.sh"
fi
