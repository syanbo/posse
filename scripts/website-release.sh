#!/bin/sh
# 发布 Posse 官网与使用文档到 Cloudflare R2（https://posse.shaoyan.uk）。
# 资源源目录：website/{index.html,docs.html} + docs/assets/readme/*.png（复用仓库截图，不重复入库）。
# 用法：
#   scripts/website-release.sh              # 校验并发布到 posse-updates R2 桶
#   scripts/website-release.sh --dry-run    # 仅执行发布前校验并打印待上传清单
#
# 说明：R2 自定义域名默认不自动把根路径 `/` 重写为 `/index.html`。
# 若希望直接访问 https://posse.shaoyan.uk/（不带 index.html），请在 Cloudflare 控制台为
# shaoyan.uk 添加一条 Transform Rule（Rewrite URL）：当 Hostname == "posse.shaoyan.uk" 且 URI Path == "/" 时重写为 "/index.html"。

set -eu

cd "$(dirname "$0")/.."

bucket="${POSSE_R2_BUCKET:-posse-updates}"
base_url="${POSSE_SITE_URL:-https://posse.shaoyan.uk}"
r2_concurrency="${POSSE_R2_CONCURRENCY:-6}"
dry_run=0

while [ $# -gt 0 ]; do
	case "$1" in
	--dry-run)
		dry_run=1
		shift
		;;
	-h|--help)
		sed -n '2,12p' "$0"
		exit 0
		;;
	*)
		echo "未知参数：$1" >&2
		exit 2
		;;
	esac
done

# 1. 发布前静态审查：页面完整性、本地资源引用、跨页锚点、无外链脚本/样式、内联 JS 语法
echo "==> 执行官网发布前审查..."
python3 - <<'EOF'
import os, re, subprocess, tempfile

idx_path = "website/index.html"
doc_path = "website/docs.html"
assets_dir = "docs/assets/readme"

for p in (idx_path, doc_path):
    if not os.path.isfile(p):
        raise SystemExit(f"缺少文件：{p}")

idx = open(idx_path, encoding="utf-8").read()
doc = open(doc_path, encoding="utf-8").read()
idx_ids = set(re.findall(r'\bid=["\']([^"\']+)["\']', idx))
doc_ids = set(re.findall(r'\bid=["\']([^"\']+)["\']', doc))

referenced_assets = set()
for name, txt, own_ids in ((idx_path, idx, idx_ids), (doc_path, doc, doc_ids)):
    ext = re.findall(r'<(?:script|link|img)[^>]*(?:src|href)=["\']https?://[^"\']+["\']', txt)
    if ext:
        raise SystemExit(f"{name} 存在外链资源（禁止依赖 CDN）：{ext}")
    for asset in set(re.findall(r'\./assets/([A-Za-z0-9_.-]+)', txt)):
        fp = os.path.join(assets_dir, asset)
        if not os.path.isfile(fp):
            raise SystemExit(f"{name} 引用的资源不存在：{fp}")
        referenced_assets.add(asset)
    for frag in set(re.findall(r'\./docs\.html#([A-Za-z0-9_-]+)', txt)):
        if frag not in doc_ids:
            raise SystemExit(f"{name} 存在失效文档锚点：./docs.html#{frag}")
    for frag in set(re.findall(r'href="#([A-Za-z0-9_-]+)"', txt)):
        if frag not in own_ids:
            raise SystemExit(f"{name} 存在失效页内锚点：#{frag}")
    for i, js in enumerate(re.findall(r'<script>(.*?)</script>', txt, flags=re.S)):
        with tempfile.NamedTemporaryFile("w", suffix=".js", delete=False) as tf:
            tf.write(js)
            tp = tf.name
        try:
            r = subprocess.run(["node", "--check", tp], capture_output=True, text=True)
        finally:
            os.unlink(tp)
        if r.returncode != 0:
            raise SystemExit(f"{name} 内联脚本 #{i} 语法错误：\n{r.stderr}")

print(f"校验通过：2 个页面 + {len(referenced_assets)} 个图片资源 ({', '.join(sorted(referenced_assets))})")
EOF

# 收集实际引用的图片资源，按 barrier 顺序构造上传批次（先图片、后 HTML）
work_dir="$(mktemp -d "${TMPDIR:-/tmp}/posse-site-release.XXXXXX")"
trap 'rm -rf "$work_dir"' EXIT

batch_file="$work_dir/batch.tsv"
python3 - <<'EOF' >"$batch_file"
import os, re
assets_dir = "docs/assets/readme"
referenced = set()
for p in ("website/index.html", "website/docs.html"):
    txt = open(p, encoding="utf-8").read()
    referenced.update(re.findall(r'\./assets/([A-Za-z0-9_.-]+)', txt))

for name in sorted(referenced):
    src = os.path.join(assets_dir, name)
    ctype = "image/png" if name.endswith(".png") else "application/octet-stream"
    print(f"put\tassets/{name}\t{src}\t{ctype}\tpublic, max-age=604800")

print("barrier")
print("put\tindex.html\twebsite/index.html\ttext/html; charset=utf-8\tno-cache")
print("put\tdocs.html\twebsite/docs.html\ttext/html; charset=utf-8\tno-cache")
EOF

if [ "$dry_run" -eq 1 ]; then
	echo "==> --dry-run 待上传清单（目标桶：${bucket}）："
	cat "$batch_file"
	exit 0
fi

# 2. 加载 R2 S3 凭证（与 scripts/release.sh 保持一致）
r2_env="${POSSE_R2_ENV:-$HOME/Library/Application Support/Posse/r2.env}"
if [ -z "${R2_ACCESS_KEY_ID:-}" ] && [ -f "$r2_env" ]; then
	set -a
	. "$r2_env"
	set +a
fi

if [ -n "${R2_ACCESS_KEY_ID:-}" ] && [ -n "${R2_SECRET_ACCESS_KEY:-}" ] && { [ -n "${R2_ACCOUNT_ID:-}" ] || [ -n "${R2_ENDPOINT:-}" ]; }; then
	r2upload_bin="$work_dir/r2upload"
	echo "==> 构建 r2upload 并校验 R2 桶连接（${bucket}）..."
	go build -o "$r2upload_bin" ./tools/r2upload
	"$r2upload_bin" --bucket "$bucket" --check
	echo "==> 开始并发上传官网资源与页面..."
	"$r2upload_bin" --bucket "$bucket" --concurrency "$r2_concurrency" --batch <"$batch_file"
else
	echo "==> 未检测到 r2.env，回退 wrangler 上传..."
	wrangler() { npx --yes wrangler@4 "$@"; }
	if ! wrangler whoami >/dev/null 2>&1; then
		echo "wrangler 未登录且未找到 $r2_env，请先登录或配置 R2 凭证" >&2
		exit 1
	fi
	while IFS="$(printf '\t')" read -r op key src ctype cache; do
		[ "$op" = "put" ] || continue
		wrangler r2 object put "$bucket/$key" --file "$src" --content-type "$ctype" ${cache:+--cache-control "$cache"} --remote
	done <"$batch_file"
fi

echo ""
echo "发布完成："
echo "  官网首页：${base_url}/index.html"
echo "  使用文档：${base_url}/docs.html"
