#!/bin/sh
# 把一个已发布的 Mac 版发成 GitHub Release：说明取 CHANGELOG.md 的这一节，附上两个平台的 dmg。
# 在 scripts/release.sh 发布、推送提交和标签之后运行；重复运行只更新说明、覆盖附件。
#
#   scripts/github-release.sh                 mygo.json 里现在的版本
#   scripts/github-release.sh 0.2.0
#   scripts/github-release.sh --arm64-only    仅上传 Apple Silicon DMG（配合 scripts/release.sh --arm64-only）
set -eu
cd "$(dirname "$0")/.."

arm64_only=0
version=
while [ $# -gt 0 ]; do
	case "$1" in
	--arm64-only)
		arm64_only=1
		shift
		;;
	-h | --help)
		sed -n '2,7p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	-*)
		echo "未知参数：$1" >&2
		exit 2
		;;
	*)
		if [ -n "$version" ]; then
			echo "只能指定一个版本号：$1" >&2
			exit 2
		fi
		version=$1
		shift
		;;
	esac
done
version=${version:-$(plutil -extract version raw mygo.json)}
tag=v$version
out=build/release/$version

if ! git ls-remote --exit-code --tags origin "refs/tags/$tag" >/dev/null; then
	echo "远端没有标签 $tag：先 git push && git push origin $tag" >&2
	exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# 附件改名成和下载站一样的 Posse-<版本>-<架构>.dmg；若本地缺 DMG（如 CI 幂等续跑时 R2 已存在），回退从 R2 下载补齐
base_url=$(plutil -extract updates.url raw mygo.json)
base_url=${base_url%/}
release_archs="arm64 amd64"
if [ "$arm64_only" -eq 1 ]; then
	release_archs="arm64"
fi
for arch in $release_archs; do
	dmg=$(ls "$out/darwin-$arch"/*.dmg 2>/dev/null || true)
	if [ -n "$dmg" ]; then
		cp "$dmg" "$work/Posse-$version-$arch.dmg"
	else
		dmg_url="$base_url/Posse-$version-$arch.dmg"
		echo "本地缺少 $out/darwin-$arch/*.dmg，尝试从 R2 下载：$dmg_url" >&2
		if ! curl -fsSL "$dmg_url" -o "$work/Posse-$version-$arch.dmg"; then
			echo "缺 $out/darwin-$arch 的 dmg 且无法从 $dmg_url 下载" >&2
			exit 1
		fi
	fi
done

# 若本次发布目录里已打出官方插件归档与签名清单（build/release/<版本>/plugins/），一并作为 Release 附件上传。
if [ -d "$out/plugins" ]; then
	for f in "$out/plugins"/posse.*.zip "$out/plugins"/posse.*-manifest.json; do
		[ -f "$f" ] || continue
		cp "$f" "$work/"
	done
fi

notes=$work/notes.md
{
	if [ "$arm64_only" -eq 1 ]; then
		echo "Apple 芯片下载 \`Posse-$version-arm64.dmg\`。"
		echo "Download \`Posse-$version-arm64.dmg\` for Apple silicon."
	else
		echo "Apple 芯片下载 \`Posse-$version-arm64.dmg\`，Intel 芯片下载 \`Posse-$version-amd64.dmg\`。"
		echo "Download \`Posse-$version-arm64.dmg\` for Apple silicon or \`Posse-$version-amd64.dmg\` for Intel."
	fi
	echo
	awk -v head="## $version" '$0 == head { on = 1; next } on && /^## / { exit } on' CHANGELOG.md
} >"$notes"
if [ "$(grep -c . "$notes")" -le 2 ]; then
	echo "CHANGELOG.md 里没有 \"## $version\" 一节" >&2
	exit 1
fi

set -- "$work"/*.dmg
for f in "$work"/posse.*.zip "$work"/posse.*-manifest.json; do
	[ -f "$f" ] || continue
	set -- "$@" "$f"
done

if gh release view "$tag" >/dev/null 2>&1; then
	gh release edit "$tag" --title "Posse $version" --notes-file "$notes"
	gh release upload "$tag" "$@" --clobber
else
	gh release create "$tag" --verify-tag --title "Posse $version" --notes-file "$notes" "$@"
fi
gh release view "$tag" --json url -q .url
