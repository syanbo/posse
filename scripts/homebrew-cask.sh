#!/bin/sh
# 同步 Mac 版到 Homebrew tap（syanbo/homebrew-tap 的 Casks/posse.rb）。
# 默认读取 mygo.json 里的当前版本，按 R2 上已发布的双架构 DMG 计算 sha256 并提交推送；
# 重复运行幂等，支持 --dry-run 仅预览不推送。
#
#   scripts/homebrew-cask.sh                  同步 mygo.json 里的当前版本
#   scripts/homebrew-cask.sh 0.1.57           同步指定版本
#   scripts/homebrew-cask.sh --dry-run        仅生成并检查语法、打印 diff，不推送
set -eu
cd "$(dirname "$0")/.."

tap_repo=${POSSE_HOMEBREW_TAP_REPO:-syanbo/homebrew-tap}
dry_run=0
version=

while [ "$#" -gt 0 ]; do
	case "$1" in
	--dry-run)
		dry_run=1
		shift
		;;
	-h | --help)
		sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	-*)
		echo "未知参数：$1" >&2
		exit 1
		;;
	*)
		if [ -n "$version" ]; then
			echo "只能指定一个版本号：$1" >&2
			exit 1
		fi
		version=$1
		shift
		;;
	esac
done

if [ -z "$version" ]; then
	version=$(plutil -extract version raw mygo.json)
fi
if ! echo "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'; then
	echo "版本号要写成 x.y.z：$version" >&2
	exit 1
fi

base_url=$(plutil -extract updates.url raw mygo.json)
base_url=${base_url%/}

work=$(mktemp -d "${TMPDIR:-/tmp}/posse-homebrew-cask.XXXXXX")
trap 'rm -rf "$work"' EXIT

sha_for_arch() {
	arch=$1
	dmg_url="$base_url/Posse-$version-$arch.dmg"
	headers="$work/headers-$arch.txt"
	code=$(curl -sSL -I -D "$headers" -o /dev/null -w '%{http_code}' "$dmg_url" || true)
	if [ "$code" != "200" ]; then
		echo "远端缺少 ${dmg_url}（HTTP ${code:-000}），请先发布 Mac 版" >&2
		exit 1
	fi
	remote_size=$(awk 'tolower($1) == "content-length:" { gsub("\r", "", $2); size = $2 } END { print size }' "$headers")

	local_dmg=
	for candidate in "build/release/$version/darwin-$arch"/*.dmg; do
		if [ -f "$candidate" ]; then
			local_dmg=$candidate
			break
		fi
	done

	if [ -n "$local_dmg" ] && [ -n "$remote_size" ]; then
		local_size=$(stat -f '%z' "$local_dmg")
		if [ "$local_size" = "$remote_size" ]; then
			shasum -a 256 "$local_dmg" | awk '{print $1}'
			return 0
		fi
	fi

	downloaded="$work/Posse-$version-$arch.dmg"
	curl -fsSL "$dmg_url" -o "$downloaded"
	shasum -a 256 "$downloaded" | awk '{print $1}'
}

arm_sha=$(sha_for_arch arm64)
intel_sha=$(sha_for_arch amd64)

cask_file="$work/posse.rb"
cat >"$cask_file" <<EOF
cask "posse" do
  arch arm: "arm64", intel: "amd64"

  version "$version"
  sha256 arm:   "$arm_sha",
         intel: "$intel_sha"

  url "$base_url/Posse-#{version}-#{arch}.dmg"
  name "Posse"
  desc "Native terminal manager for AI coding agents"
  homepage "https://github.com/syanbo/posse"

  livecheck do
    url "$base_url/update-darwin-#{arch}.json"
    strategy :json do |json|
      json["version"]
    end
  end

  auto_updates true
  depends_on macos: :ventura

  app "Posse.app"
  binary "#{appdir}/Posse.app/Contents/MacOS/Posse", target: "posse"

  zap trash: [
    "~/.posse",
    "~/Library/Application Support/Posse",
    "~/Library/Caches/com.dengbo.posse",
    "~/Library/Preferences/com.dengbo.posse.plist",
  ]
end
EOF

ruby -c "$cask_file" >/dev/null

if ! gh auth status >/dev/null 2>&1; then
	echo "gh 未登录，无法同步 ${tap_repo}：先运行 gh auth login" >&2
	exit 1
fi

tap_dir="$work/tap"
gh repo clone "$tap_repo" "$tap_dir" -- --depth 1 --quiet
mkdir -p "$tap_dir/Casks"
cp "$cask_file" "$tap_dir/Casks/posse.rb"

cd "$tap_dir"
if [ -z "$(git status --porcelain -- Casks/posse.rb)" ]; then
	echo "Homebrew Cask 已是 ${version}，无需更新"
	exit 0
fi

if [ "$dry_run" -eq 1 ]; then
	if git ls-files --error-unmatch Casks/posse.rb >/dev/null 2>&1; then
		git diff -- Casks/posse.rb
	else
		cat Casks/posse.rb
	fi
	echo "(dry-run) 未推送到 $tap_repo"
	exit 0
fi

git add Casks/posse.rb
git commit -q -m "chore: posse $version"
git push -q
echo "已同步 Homebrew Cask（${tap_repo}）：posse ${version}"
