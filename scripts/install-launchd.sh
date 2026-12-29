#!/bin/sh
# kagi-news-ja の launchd 登録スクリプト。
#
# 実行バイナリ・config・DB・ログは ~/Library/Application Support/kagi-news-ja/ に
# 置く。理由: リポジトリ（~/Documents 下）から直接 launchd で起動すると、macOS の
# 書類フォルダアクセス許可（TCC）でプロセスが無言でブロックされ、ダイアログも
# 出ないことがある。Application Support は対象外なのでこれを避けられる。
#
# 実行時刻は毎日 0:30（ローカル時刻）。Kagi News は正午 UTC 頃（日本時間 21 時頃）に
# 1 日 1 回更新されるため、0:30 の時点で参照するのはその日の確定バッチである。
# 実行は冪等（前回バッチ timestamp と同じなら何もしない）なので、
# Mac がスリープして時刻を逃しても、起床時の起動時に取りこぼし分が 1 回走る。
set -eu

cd "$(dirname "$0")/.."
REPO="$(pwd)"
RUNDIR="$HOME/Library/Application Support/kagi-news-ja"
LOGDIR="$RUNDIR/logs"

echo "building into $RUNDIR..."
mkdir -p "$RUNDIR" "$LOGDIR"
# ランタイム側へ直接ビルドする。理由: 実行中のバイナリを cp で上書きすると、
# macOS がそのファイルからの新規 exec をコード署名検証に失敗させて黙って kill する
go build -o "$RUNDIR/kagi-news-ja-server" .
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

# 毎日 0:30 ローカル時刻に実行する
HOUR=0
MIN=30

cat > /tmp/kagi-news-refresh.plist <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.kagi-news-ja.refresh</string>
  <key>ProgramArguments</key>
  <array>
    <string>$BIN</string>
    <string>-refresh</string>
    <string>-config</string>
    <string>$CONFIG</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>StartCalendarInterval</key>
  <dict>
    <key>Hour</key><integer>$HOUR</integer>
    <key>Minute</key><integer>$MIN</integer>
  </dict>
  <key>StandardOutPath</key><string>$LOGDIR/refresh.log</string>
  <key>StandardErrorPath</key><string>$LOGDIR/refresh.err</string>
</dict>
</plist>
EOF

# 常駐サーバー（PWA の配信元）。KeepAlive 付きなので、クラッシュ時と Mac 再起動後も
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

for NAME in refresh server; do
  PLIST="$HOME/Library/LaunchAgents/com.kagi-news-ja.$NAME.plist"
  launchctl unload "$PLIST" 2>/dev/null || true
  rm -f "$PLIST"
  cp /tmp/kagi-news-$NAME.plist "$PLIST"
  launchctl load "$PLIST"
  echo "installed: $PLIST"
done
rm -f /tmp/kagi-news-refresh.plist /tmp/kagi-news-server.plist
