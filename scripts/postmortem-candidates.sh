#!/usr/bin/env bash
# 扫描近期尚未收录进 docs/postmortems/ 的高危或热点 fix 提交。
# 用法：
#   scripts/postmortem-candidates.sh [--days N] [--since REF] [--check] [--json]
# 供手动核对或 posse schedule --precheck 使用（--check 模式下无候选返回 1，触发跳过）。
set -euo pipefail

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
days=7
since_ref=""
check_only=0
as_json=0

while [ $# -gt 0 ]; do
  case "$1" in
    --days)
      days="${2:-7}"
      shift 2
      ;;
    --since)
      since_ref="${2:-}"
      shift 2
      ;;
    --check)
      check_only=1
      shift
      ;;
    --json)
      as_json=1
      shift
      ;;
    -h|--help)
      sed -n '2,6p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "unknown option: $1" >&2
      exit 2
      ;;
  esac
done

exec python3 - "$repo_root" "$days" "$since_ref" "$check_only" "$as_json" <<'PY'
import json
import os
import re
import subprocess
import sys
from collections import Counter, defaultdict

repo_root, days_s, since_ref, check_s, json_s = sys.argv[1:6]
days = int(days_s)
check_only = check_s == "1"
as_json = json_s == "1"

pm_dir = os.path.join(repo_root, "docs", "postmortems")
recorded_shas = set()
max_num = 0

if os.path.isdir(pm_dir):
    for name in os.listdir(pm_dir):
        m = re.match(r"^(\d{3})-.*\.md$", name)
        if m:
            max_num = max(max_num, int(m.group(1)))
        path = os.path.join(pm_dir, name)
        if not os.path.isfile(path):
            continue
        if name.endswith(".md") or name == ".ignored-shas":
            with open(path, "r", encoding="utf-8", errors="ignore") as f:
                text = f.read()
            for sha in re.findall(r"\b[0-9a-f]{7,40}\b", text):
                recorded_shas.add(sha[:7])
                recorded_shas.add(sha[:8])

cmd = [
    "git",
    "-C",
    repo_root,
    "log",
    "--no-merges",
    "--grep=^fix",
    "--date=short",
    "--pretty=format:@@@%H%x09%h%x09%ad%x09%s",
    "--name-only",
]
if since_ref:
    cmd.append(f"{since_ref}..HEAD")
else:
    cmd.append(f"--since={days} days ago")

out = subprocess.check_output(cmd, text=True, errors="replace")

commits = []
cur = None
for raw in out.splitlines():
    if raw.startswith("@@@"):
        if cur:
            commits.append(cur)
        parts = raw[3:].split("\t", 3)
        if len(parts) < 4:
            cur = None
            continue
        cur = {
            "hash": parts[0],
            "short": parts[1],
            "date": parts[2],
            "subject": parts[3],
            "files": [],
        }
    elif cur is not None and raw.strip():
        cur["files"].append(raw.strip())
if cur:
    commits.append(cur)

def is_src_file(path: str) -> bool:
    if path.startswith(("docs/", "locales/", "local-html/", ".github/", "mobile/lib/l10n/")):
        return False
    if path.endswith(("_test.go", "_test.dart", "_gen.go", ".md", ".json", ".arb")):
        return False
    return path.endswith((".go", ".dart", ".swift", ".m", ".mm", ".kt", ".sh"))

# 高频聚合入口文件改动面广，仅靠“连修次数”易误报，不参与热点连修计数
HUB_FILES = {
    "internal/app/app.go",
    "internal/app/view.go",
    "internal/app/style.go",
    "internal/app/icons.go",
    "internal/errtext/zh.go",
    "internal/daemon/daemon.go",
}

file_hits = Counter()
for c in commits:
    for f in set(c["files"]):
        if is_src_file(f) and f not in HUB_FILES:
            file_hits[f] += 1

RISK_RE = re.compile(
    r"panic|死锁|竞态|越界|提权|权限|隔离|内存|oom|崩溃|闪退|卡死|泄露|泄漏|回绕|溢出|(?<!测试)覆盖(?!测试|率)|丢包|丢失|重入|孤儿|回归|安全|并发|race|deadlock|leak|crash|security|escalat|corrupt|freeze|stall|hang",
    re.IGNORECASE,
)

candidates = []
for c in commits:
    if c["short"][:7] in recorded_shas or c["short"][:8] in recorded_shas or c["hash"][:8] in recorded_shas:
        continue
    reasons = []
    m = RISK_RE.findall(c["subject"])
    if m:
        uniq = sorted(set(x.lower() for x in m))
        reasons.append("高危词:" + "/".join(uniq[:4]))
    hot_files = [f for f in c["files"] if is_src_file(f) and f not in HUB_FILES and file_hits[f] >= 3]
    if hot_files:
        reasons.append("热点连修(≥3):" + ",".join(os.path.basename(f) for f in hot_files[:3]))
    if not reasons:
        continue
    src_files = [f for f in c["files"] if is_src_file(f)]
    candidates.append(
        {
            "sha": c["short"],
            "date": c["date"],
            "subject": c["subject"],
            "reasons": reasons,
            "files": src_files[:8],
        }
    )

if check_only:
    if candidates:
        shas = ",".join(c["sha"] for c in candidates[:6])
        print(f"[postmortem] candidates={len(candidates)} ({shas})")
        sys.exit(0)
    print("[postmortem] candidates=0")
    sys.exit(1)

if as_json:
    print(
        json.dumps(
            {
                "nextId": f"{max_num + 1:03d}",
                "count": len(candidates),
                "candidates": candidates,
            },
            ensure_ascii=False,
            indent=2,
        )
    )
    sys.exit(0)

print(f"下一编号：{max_num + 1:03d} | 未收录候选：{len(candidates)} 条")
if not candidates:
    sys.exit(0)
print("")
for c in candidates:
    print(f"- {c['sha']} ({c['date']}) {c['subject']}")
    print(f"  命中：{' ; '.join(c['reasons'])}")
    if c["files"]:
        print(f"  文件：{', '.join(c['files'])}")
PY
