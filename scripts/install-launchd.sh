#!/bin/sh
# kagi-news-ja の launchd 登録スクリプト。
#
# 常駐サーバー 1 プロセスに取得・翻訳も内蔵しており、launchd への登録は
# com.kagi-news-ja.server の 1 件だけ。日次の取得・翻訳はサーバー内の
# スケジューラ（起動直後 1 回 + config.json の refresh_times ごと）が行う。
# 既定の refresh_times は 00:30 のみ。shasetsu.jp を含める場合は 18:30 など
# を追加する
#
# 実行バイナリ・config・DB・ログは ~/Library/Application Support/kagi-news-ja/ に
# 置く。理由: リポジトリ（~/Documents 下）から直接 launchd で起動すると、macOS の
# 書類フォルダアクセス許可（TCC）でプロセスが無言でブロックされ、ダイアログも
# 出ないことがある。Application Support は対象外なのでこれを避けられる。
#
# Kagi News は正午 UTC 頃（日本時間 21 時頃）に 1 日 1 回更新されるため、
# 0:30 の時点で参照するのはその日の確定バッチである。
set -eu

cd "$(dirname "$0")/.."
REPO="$(pwd)"
RUNDIR="$HOME/Library/Application Support/kagi-news-ja"
LOGDIR="$RUNDIR/logs"

echo "building into $RUNDIR..."
mkdir -p "$RUNDIR" "$LOGDIR"
# ランタイム側へ直接ビルドする。理由: 実行中のバイナリを cp で上書きすると、
# macOS がそのファイルからの新規 exec をコード署名検証に失敗させて黙って kill する
go build -o "$RUNDIR/kagi-news-ja-server" ./cmd/kagi-news-ja
# 署名状態が壊れた場合（実行中ファイルの上書きなど）に備えてアドホック再署名する。
# 罪のない新規ビルドでも配置先によって exec が黙って kill される事例があった
codesign -s - -f "$RUNDIR/kagi-news-ja-server" >/dev/null
cp -f config.json "$RUNDIR/config.json"

# リポジトリに DB がある（開発用に手動実行していた）なら、ランタイム側へ引き継ぐ
if [ -f kagi-news.db ] && [ ! -f "$RUNDIR/kagi-news.db" ]; then
  cp kagi-news.db "$RUNDIR/kagi-news.db"
  echo "migrated kagi-news.db"
fi

BIN="$RUNDIR/kagi-news-ja-server"
CONFIG="$RUNDIR/config.json"

# 旧構成（refresh 専用 agent と server agent の 2 件構成）からの移行。
# refresh 専用 agent が残っていれば撤去する。2 件が同じバイナリ名だったため、
# システム設定のバックグラウンド項目に同名の行が 2 行並ぶ原因だった
LEGACY="$HOME/Library/LaunchAgents/com.kagi-news-ja.refresh.plist"
if [ -f "$LEGACY" ]; then
  launchctl unload "$LEGACY" 2>/dev/null || true
  rm -f "$LEGACY"
  echo "removed legacy: com.kagi-news-ja.refresh (refresh is now built into the server)"
fi

# 常駐サーバー（PWA の配信元と日次の取得・翻訳）。KeepAlive 付きなので、クラッシュ時と Mac 再起動後も
# 自動で立ち上がる
cat > /tmp/kagi-news-server.plist <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.kagi-news-ja.server</string>
  <key>ProgramArguments</key>
  <array>
    <string>$BIN</string>
    <string>-config</string>
    <string>$CONFIG</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$LOGDIR/server.log</string>
  <key>StandardErrorPath</key><string>$LOGDIR/server.err</string>
</dict>
</plist>
EOF

for NAME in server; do
  PLIST="$HOME/Library/LaunchAgents/com.kagi-news-ja.$NAME.plist"
  launchctl unload "$PLIST" 2>/dev/null || true
  rm -f "$PLIST"
  cp /tmp/kagi-news-$NAME.plist "$PLIST"
  launchctl load "$PLIST"
  echo "installed: $PLIST"
done
rm -f /tmp/kagi-news-refresh.plist /tmp/kagi-news-server.plist

# 反映確認。launchd 再登録直後は起動完了を待つ必要があるため、リトライ付きで
# AGENTS.md の反映確認手順（稼働中サーバーの応答とディスクの web/ の比較）を実行する。
# 失敗時はスクリプト全体を非ゼロで終了させ、反映漏れを見逃さない
echo "smoke: verifying the running server reflects the new build..."
SMOKE_OK=""
for i in 1 2 3 4 5 6 7 8 9 10; do
  if "$REPO/scripts/smoke.sh" deployed; then
    SMOKE_OK=1
    break
  fi
  sleep 1
done
if [ -z "$SMOKE_OK" ]; then
  echo "smoke failed after 10 attempts; see $LOGDIR/server.err" >&2
  exit 1
fi
