#!/usr/bin/env bash
# 将单个 Go 包的测试编译一次后按用例名拆分为 N 个独立进程并行执行，
# 在不共享包级全局变量的前提下吃满当前机器的多核 CPU。
set -euo pipefail

if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
  echo "usage: $0 <pkg> <shards> [timeout]" >&2
  exit 2
fi

pkg="$1"
shards="$2"
timeout="${3:-15m}"

if ! [[ "$shards" =~ ^[1-9][0-9]*$ ]]; then
  echo "invalid shards: $shards" >&2
  exit 2
fi

pkg_dir="$(go list -f '{{.Dir}}' "$pkg")"
tmp_dir="$(mktemp -d)"
trap 'rm -rf "$tmp_dir"' EXIT

bin="$tmp_dir/pkg.test"
t_build_start="$(date +%s)"
go test -c -o "$bin" "$pkg"
t_build_end="$(date +%s)"
echo "[$pkg] compiled test binary in $((t_build_end - t_build_start))s"

tests_file="$tmp_dir/tests.txt"
(cd "$pkg_dir" && "$bin" -test.list '^(Test|Example|Fuzz)') | grep -E '^(Test|Example|Fuzz)' | LC_ALL=C sort > "$tests_file" || true

total="$(wc -l < "$tests_file" | tr -d ' ')"
if [ "$total" -eq 0 ]; then
  echo "[$pkg] no tests to run"
  exit 0
fi

# 轮转分配排序后的用例名，避免同一测试文件里的慢用例扎堆到单个分片
awk -v n="$shards" -v dir="$tmp_dir" '
  {
    idx = (NR - 1) % n
    file = sprintf("%s/shard_%d.list", dir, idx)
    print $0 >> file
  }
' "$tests_file"

pids=()
active_shards=()
t_run_start="$(date +%s)"

for ((i = 0; i < shards; i++)); do
  list_file="$tmp_dir/shard_${i}.list"
  if [ ! -s "$list_file" ]; then
    continue
  fi
  # 用 | 拼接精确匹配正则；用例名仅含 Go 标识符字符，无需额外转义
  regex="^($(paste -sd '|' "$list_file"))$"
  log_file="$tmp_dir/shard_${i}.log"
  count="$(wc -l < "$list_file" | tr -d ' ')"
  active_shards+=("$i")
  (
    t0="$(date +%s)"
    rc=0
    (cd "$pkg_dir" && "$bin" -test.timeout "$timeout" -test.run "$regex") > "$log_file" 2>&1 || rc=$?
    t1="$(date +%s)"
    echo "$rc $((t1 - t0)) $count" > "$tmp_dir/shard_${i}.meta"
    exit "$rc"
  ) &
  pids+=("$!")
done

failed=0
for idx in "${!pids[@]}"; do
  shard="${active_shards[$idx]}"
  pid="${pids[$idx]}"
  rc=0
  wait "$pid" || rc=$?
  read -r _ elapsed count < "$tmp_dir/shard_${shard}.meta"
  if [ "$rc" -eq 0 ]; then
    echo "[$pkg] shard $((shard + 1))/$shards PASS (${count} tests, ${elapsed}s)"
  else
    echo "[$pkg] shard $((shard + 1))/$shards FAIL (exit=${rc}, ${count} tests, ${elapsed}s)"
    echo "----- shard $((shard + 1)) output -----"
    cat "$tmp_dir/shard_${shard}.log"
    echo "----- end shard $((shard + 1)) output -----"
    failed=1
  fi
done

t_run_end="$(date +%s)"
echo "[$pkg] total wall=$((t_run_end - t_run_start))s across ${#active_shards[@]} shards (${total} tests)"
exit "$failed"
