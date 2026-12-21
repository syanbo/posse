#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
IOS_DIR="$ROOT/mobile/ios"
GOLDEN="$ROOT/testdata/desk/golden_vectors.json"
TMP_BIN="$(mktemp /tmp/desk-golden-swift.XXXXXX)"
trap 'rm -f "$TMP_BIN"' EXIT

xcrun swiftc \
  "$IOS_DIR/Runner/DeskProtocol.swift" \
  "$IOS_DIR/Runner/DeskReceiverCore.swift" \
  "$IOS_DIR/tool/desk_golden_main.swift" \
  -o "$TMP_BIN"

"$TMP_BIN" "$GOLDEN"
