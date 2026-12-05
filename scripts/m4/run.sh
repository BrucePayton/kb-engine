#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
portfile=$(mktemp)
python3 scripts/m4/fake_feishu.py >"$portfile" & pid=$!
trap 'kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; rm -f "$portfile"' EXIT
for i in {1..100}; do [[ -s "$portfile" ]] && break; sleep .05; done
export M4_FAKE_FEISHU=$(cat "$portfile")
[[ $M4_FAKE_FEISHU == http://127.0.0.1:* ]]
GOPROXY=off go test -count=1 -run '^TestM4LoopbackWiki640$' -v ./internal/datasource/connector/feishu/wiki
