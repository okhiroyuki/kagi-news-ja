#!/bin/sh
# kagi-news-ja の launchd 登録スクリプト。
# 実行時刻は毎日 0:30（ローカル時刻）。Kagi News は正午 UTC 頃（日本時間 21 時頃）に
# 1 日 1 回更新されるため、0:30 の時点で参照するのはその日の確定バッチである。
# 実行は冪等（前回バッチ timestamp と同じなら何もしない）なので、
# Mac がスリープして時刻を逃しても、起床時の起動時に取りこぼし分が 1 回走る。
set -eu

cd "$(dirname "$0")/.."
REPO="$(pwd)"
BIN="$REPO/kagi-news-ja-server"
LABEL="com.kagi-news-ja.refresh"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
LOGDIR="$REPO/logs"

echo "building..."
go build -o "$BIN" .

# 毎日 0:30 ローカル時刻に実行する
HOUR=0
MIN=30

mkdir -p "$LOGDIR"
cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$LABEL</string>
  <key>ProgramArguments</key>
  <array>
    <string>$BIN</string>
    <string>-refresh</string>
    <string>-config</string>
    <string>$REPO/config.json</string>
  </array>
  <key>StartCalendarInterval</key>
  <dict>
    <key>Hour</key><integer>$HOUR</integer>
    <key>Minute</key><integer>$MIN</integer>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>StandardOutPath</key><string>$LOGDIR/refresh.log</string>
  <key>StandardErrorPath</key><string>$LOGDIR/refresh.err</string>
</dict>
</plist>
EOF

launchctl unload "$PLIST" 2>/dev/null || true
launchctl load "$PLIST"
echo "installed: $PLIST"

# 常駐サーバー（PWA の配信元）も launchd に登録する。KeepAlive 付きなので、
# クラッシュ時と Mac 再起動後も自動で立ち上がる
SLABEL="com.kagi-news-ja.server"
SPLIST="$HOME/Library/LaunchAgents/$SLABEL.plist"
cat > "$SPLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$SLABEL</string>
  <key>ProgramArguments</key>
  <array>
    <string>$BIN</string>
    <string>-config</string>
    <string>$REPO/config.json</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$LOGDIR/server.log</string>
  <key>StandardErrorPath</key><string>$LOGDIR/server.err</string>
</dict>
</plist>
EOF

launchctl unload "$SPLIST" 2>/dev/null || true
launchctl load "$SPLIST"
echo "installed: $SPLIST"
