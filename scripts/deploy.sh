#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
MODE="${1:-all}"
if [ -f "$ROOT/private/deploy.env" ]; then
  . "$ROOT/private/deploy.env"
fi
VPS="${FLOCKR_DEPLOY_HOST:?set FLOCKR_DEPLOY_HOST to an SSH host}"
REMOTE_DIR="${FLOCKR_DEPLOY_DIR:-/opt/flockr}"

export PATH="/opt/homebrew/bin:/usr/local/go/bin:$HOME/.bun/bin:$PATH"

compile_web() {
  (cd "$ROOT/web" && bun run build)
}

compile_go() {
  (cd "$ROOT" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags="-s -w" -o "$ROOT/clankr-linux-amd64" ./cmd/clankr)
}

compile_all() {
  compile_web &
  PID_WEB=$!
  compile_go &
  PID_GO=$!
  wait "$PID_WEB"
  wait "$PID_GO"
}

send_web() {
  rsync -az --delete "$ROOT/web/dist/" "$VPS:$REMOTE_DIR/web/dist/"
}

send_go() {
  rsync -az --delay-updates "$ROOT/clankr-linux-amd64" "$VPS:$REMOTE_DIR/bin/clankr"
  rsync -az "$ROOT/scripts/pi-infer.ts" "$VPS:$REMOTE_DIR/scripts/pi-infer.ts"
  ssh "$VPS" "docker restart flockr"
}

send_image() {
  ssh "$VPS" "mkdir -p $REMOTE_DIR/next/scripts $REMOTE_DIR/next/web && rm -f $REMOTE_DIR/next/compose.override.yaml $REMOTE_DIR/next/Caddyfile"
  rsync -az "$ROOT/Dockerfile" "$ROOT/compose.yaml" "$ROOT/clankr-linux-amd64" "$VPS:$REMOTE_DIR/next/"
  for extra in compose.override.yaml Caddyfile; do
    if [ -f "$ROOT/private/$extra" ]; then
      rsync -az "$ROOT/private/$extra" "$VPS:$REMOTE_DIR/next/$extra"
    fi
  done
  rsync -az "$ROOT/scripts/pi-infer.ts" "$VPS:$REMOTE_DIR/next/scripts/pi-infer.ts"
  rsync -az --delete "$ROOT/web/dist/" "$VPS:$REMOTE_DIR/next/web/dist/"
  ssh "$VPS" "cd $REMOTE_DIR && SBX_INSTALL_URL='${SBX_INSTALL_URL:-}' bash -s" <<'REMOTE'
set -euo pipefail
docker tag flockr:latest flockr:previous
docker build --platform linux/amd64 --build-arg "SBX_INSTALL_URL=$SBX_INSTALL_URL" -t flockr:latest next
rm -rf previous
mkdir -p previous/bin previous/scripts previous/web
for f in compose.yaml compose.override.yaml Caddyfile; do
  if [ -f "$f" ]; then cp -a "$f" previous/; fi
done
cp -a bin/clankr previous/bin/
cp -a scripts/pi-infer.ts previous/scripts/
cp -a web/dist previous/web/
docker compose stop flockr
cp next/compose.yaml .
for f in compose.override.yaml Caddyfile; do
  if [ -f "next/$f" ]; then cp "next/$f" .; else rm -f "$f"; fi
done
cp next/clankr-linux-amd64 bin/clankr
cp next/scripts/pi-infer.ts scripts/pi-infer.ts
rsync -a --delete next/web/dist/ web/dist/
docker compose run --rm -T --no-deps --user 0 --entrypoint chown flockr -R flockr:flockr /app/data /home/flockr/.pi/agent < /dev/null
docker compose up -d flockr
docker exec flockr curl -fsS --retry 60 --retry-delay 1 --retry-all-errors http://127.0.0.1:8787/healthz
REMOTE
}

rollback_image() {
  ssh "$VPS" "cd $REMOTE_DIR && bash -s" <<'REMOTE'
set -euo pipefail
test -f previous/compose.yaml
docker tag flockr:previous flockr:latest
docker compose stop flockr
cp previous/compose.yaml .
for f in compose.override.yaml Caddyfile; do
  if [ -f "previous/$f" ]; then cp "previous/$f" .; else rm -f "$f"; fi
done
cp previous/bin/clankr bin/clankr
cp previous/scripts/pi-infer.ts scripts/pi-infer.ts
rsync -a --delete previous/web/dist/ web/dist/
docker compose up -d flockr
docker exec flockr curl -fsS --retry 60 --retry-delay 1 --retry-all-errors http://127.0.0.1:8787/healthz
REMOTE
}

case "$MODE" in
  web)
    compile_web
    send_web
    ;;
  go)
    compile_go
    send_go
    ;;
  all)
    compile_all
    send_web
    send_go
    ;;
  image)
    compile_all
    send_image
    ;;
  rollback)
    rollback_image
    ;;
  *)
    echo "usage: $0 [all|web|go|image|rollback]" >&2
    exit 1
    ;;
esac
