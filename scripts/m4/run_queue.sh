#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
portfile=$(mktemp); tag="kb-m4-$$"; pid=''
cleanup(){ [[ -z $pid ]] || kill "$pid" 2>/dev/null || true; [[ -z $pid ]] || wait "$pid" 2>/dev/null || true; docker rm -fv "${tag}-pg" "${tag}-redis" >/dev/null 2>&1 || true; docker network rm "$tag" >/dev/null 2>&1 || true; rm -f "$portfile"; }; trap cleanup EXIT
docker network create "$tag" >/dev/null
docker run -d --rm --network "$tag" --name "${tag}-pg" --tmpfs /var/lib/postgresql/data -e POSTGRES_DB=m4_gate -e POSTGRES_HOST_AUTH_METHOD=trust -p 127.0.0.1::5432 postgres:15-alpine >/dev/null
docker run -d --rm --network "$tag" --name "${tag}-redis" -p 127.0.0.1::6379 redis:7-alpine >/dev/null
for i in {1..120}; do docker exec "${tag}-pg" pg_isready -h 127.0.0.1 -U postgres -d m4_gate >/dev/null 2>&1 && break; sleep .25; done
M4_FAIL_PAGE_ONCE=1 python3 scripts/m4/fake_feishu.py >"$portfile" & pid=$!; for i in {1..100}; do [[ -s "$portfile" ]] && break; sleep .05; done
export M4_FIXTURE_QUEUE=1 M4_FAKE_FEISHU=$(cat "$portfile") M4_PG_PORT=$(docker port "${tag}-pg" 5432/tcp |cut -d: -f2) M4_REDIS_PORT=$(docker port "${tag}-redis" 6379/tcp |cut -d: -f2)
[[ $M4_FAKE_FEISHU == http://127.0.0.1:* && $M4_PG_PORT =~ ^[0-9]+$ && $M4_REDIS_PORT =~ ^[0-9]+$ ]]
GOPROXY=off go test -count=1 -timeout 3m -run '^TestM4QueueWiki640$' -v ./internal/application/service
