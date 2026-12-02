#!/usr/bin/env bash
# @posse.title Quick Workspace Info
# @posse.description Print current Posse workspace and terminal context
# @posse.mode toast
set -euo pipefail
echo "Workspace=${POSSE_WORKSPACE_ID:-none} Terminal=${POSSE_TERMINAL_ID:-none} Home=${POSSE_HOME:-none}"
