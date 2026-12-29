#!/bin/sh
# kagi-news-ja の launchd 登録スクリプト。
# Kagi News は正午 UTC 頃（更新完了は 12:30〜12:45 UTC）に 1 日 1 回更新されるため、
# 12:45 UTC をローカル時刻に換算した時刻に -refresh を実行する。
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

# 12:45 UTC をローカル時刻に換算する
EPOCH=$(TZ=UTC date -j -f '%Y-%m-%d %H:%M' "$(date -u +%Y-%m-%d) 12:45" '+%s')
LOCAL=$(date -r "$EPOCH" '+%H %M')
HOUR=${LOCAL% *}
MIN=${LOCAL#* }
echo "scheduling daily at $HOUR:$MIN local (12:45 UTC)"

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
