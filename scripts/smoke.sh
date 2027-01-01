#!/bin/sh
# kagi-news-ja のスモーク確認。
#
# boot:     一時 config・一時 DB でビルドして起動し、静的配信と API 応答を確認する。
#           CI とローカルの事前確認用。本体側で KAGI_NEWS_NO_REFRESH を効かせる
#           ため、news.kagi.com への取得も fm CLI への翻訳も行わない。
# deployed: AGENTS.md の反映確認手順を自動化する。稼働中サーバーの /static/ 応答を
#           ディスクの internal/kaginews/web/ と比較し、再ビルド漏れ・launchd 未再登録を検知する。
#
# 使い方: scripts/smoke.sh [boot|deployed] [ポート]
#   boot     の既定ポートは 18438（SMOKE_PORT で上書き可）
#   deployed の既定ポートは 8438（config.json の port）
set -eu
cd "$(dirname "$0")/.."

MODE="${1:-boot}"

boot() {
  TMP="$(mktemp -d "${TMPDIR:-/tmp}/kagi-news-smoke.XXXXXX")"
  PORT="${SMOKE_PORT:-18438}"
  PID=""
  cleanup() {
    kill "$PID" 2>/dev/null || true
    rm -rf "$TMP"
  }
  trap cleanup EXIT INT TERM

  echo "smoke(boot): building..."
  go build -o "$TMP/kagi-news-ja-server" ./cmd/kagi-news-ja
  cat > "$TMP/config.json" <<EOF
{"port": $PORT, "db_path": "$TMP/kagi-news.db", "categories": [{"name": "world", "file": "world.json", "translate": false}]}
EOF
  KAGI_NEWS_NO_REFRESH=1 "$TMP/kagi-news-ja-server" -config "$TMP/config.json" &
  PID=$!

  i=0
  until curl -fsS "http://127.0.0.1:$PORT/api/status" >/dev/null 2>&1; do
    i=$((i + 1))
    if [ "$i" -ge 50 ]; then
      echo "smoke(boot): server did not start within 10s" >&2
      exit 1
    fi
    sleep 0.2
  done
  echo "smoke(boot): server is up on :$PORT"

  check() { # $1=PATH $2=期待する部分文字列
    BODY="$(curl -fsS "http://127.0.0.1:$PORT$1")"
    case "$BODY" in
    *"$2"*) echo "ok: $1" ;;
    *) echo "smoke(boot): $1 does not contain '$2'" >&2; exit 1 ;;
    esac
  }

  check "/api/status" '"state"'
  check "/api/categories" '"world"'
  check "/sw.js" 'kagi-news-v'
  check "/" '<html lang="ja">'

  # 静的配信が未知のパスを握りつぶしていないか（404 を返すこと）
  if curl -fsS -o /dev/null "http://127.0.0.1:$PORT/no-such-file" 2>/dev/null; then
    echo "smoke(boot): /no-such-file unexpectedly returned 200" >&2
    exit 1
  fi
  echo "ok: unknown path returns 404"
  echo "smoke(boot): all checks passed"
}

deployed() {
  PORT="${2:-8438}"
  BASE="http://127.0.0.1:$PORT"
  echo "smoke(deployed): checking running server on :$PORT"

  # ディスクの PWA ファイルが稼働中サーバーに反映されているかを 1 ファイルずつ比較する。
  # AGENTS.md の「ディスクのファイルではなく稼働中サーバーの応答で確認する」手順
  TMPBODY="$(mktemp "${TMPDIR:-/tmp}/kagi-news-body.XXXXXX")"
  trap 'rm -f "$TMPBODY"' EXIT INT TERM
  WEBDIR="internal/kaginews/web"
  for FILE in index.html app.js style.css sw.js manifest.json; do
    curl -fsS "$BASE/static/$FILE" > "$TMPBODY"
    if ! cmp -s "$TMPBODY" "$WEBDIR/$FILE"; then
      echo "smoke(deployed): /static/$FILE differs from $WEBDIR/$FILE (rebuild or launchd reload missed)" >&2
      exit 1
    fi
    echo "ok: /static/$FILE matches $WEBDIR/$FILE"
  done

  # ブラウザが最初に読むルートも比較する（/ → index.html の静的マップの退行を縛る）
  curl -fsS "$BASE/" > "$TMPBODY"
  if ! cmp -s "$TMPBODY" "$WEBDIR/index.html"; then
    echo "smoke(deployed): / differs from $WEBDIR/index.html" >&2
    exit 1
  fi
  echo "ok: / matches $WEBDIR/index.html"

  BODY="$(curl -fsS "$BASE/api/categories")"
  case "$BODY" in
  *'"name"'*) echo "ok: /api/categories" ;;
  *) echo "smoke(deployed): /api/categories unexpected: $BODY" >&2; exit 1 ;;
  esac
  echo "smoke(deployed): all checks passed"
}

case "$MODE" in
boot) boot ;;
deployed) deployed "$@" ;;
*) echo "usage: scripts/smoke.sh [boot|deployed] [port]" >&2; exit 2 ;;
esac
