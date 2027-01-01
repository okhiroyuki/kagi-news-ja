# kagi-news-ja のリポジトリルール

エージェントやエディタで作業するときに守るルールです。

## 変更を稼働中のサーバーに反映する

- `internal/kaginews/web/` 配下（index.html、app.js、style.css、sw.js）は `internal/kaginews/static.go` の `go:embed` で実行バイナリに埋め込まれる。ファイルを編集しただけでは稼働中のサーバーには反映されない
- 反映には `scripts/install-launchd.sh` を実行する。このスクリプトが再ビルド、アドホック再署名、launchd の再登録までを行い、最後に `scripts/smoke.sh deployed` で反映確認まで自動で行う。`config.json` の変更も同じ手順で反映する
- 反映確認は、稼働中サーバーの `/static/` 応答とディスクの `internal/kaginews/web/` を 1 ファイルずつ比較することで行う。ディスクのファイルではなく稼働中サーバーの応答で判断するのが原則で、ブラウザ画面の見た目だけで判断しない
- 自動確認を使えないときは、`http://127.0.0.1:8438/static/sw.js` や `/static/app.js` の中身を取得して、意図した変更が含まれるかを見る。取得ツールの出力は途中で切れることがあるため、確認する語句が見つからないときは出力の全文を取得してから判定する（ファイル後半にしかない変更が「見つからない」だけの偽陰性になる）
- `internal/kaginews/web/` 配下のファイルを変えたら、sw.js の `CACHE` 定数（`kagi-news-vN`）を必ず上げる。Service Worker はシェルを cache-first で配るため、バンプしないと端末が旧ファイルを出し続ける。クエリ文字列（`?v=N`）によるキャッシュ無効化は行わない（静的配信は `Cache-Control: no-cache` なので、無効化は CACHE バンプに一元する）
- 見た目だけの変更は 1 日の分を 1 コミットにまとめる。CACHE バンプのたびに全端末が全データを再取得するため、バンプ回数を抑える

## テストとCI

- Go は `go test ./...`、フロントは `npx vitest run`、起動確認は `scripts/smoke.sh boot` で回る。いずれも `.mise.toml` のタスク（`mise run test:go`、`mise run test:web`、`mise run smoke`）で同じ内容を実行できる。GitHub Actions（.github/workflows/ci.yml）が push ごとに同じ 3 本を実行する
- テストは密閉的に書く。`KAGI_NEWS_NO_REFRESH=1` を設定すると server.go の `StartRefreshScheduler` が起動直後の取得と日次スケジューラをスキップするため、サーバーの起動確認はネットワークも `fm` CLI も使わずにできる
- `internal/kaginews/web/` は `go:embed` の対象になるため、フロントのテストファイルは `tests/` 配下に置き、`internal/kaginews/web/` の中に置かない

## 並行作業があるときの確認

- このリポジトリは OpenCode・Claude Code・エディタなど複数のセッションから並行して編集されることがある
- ビルド・デプロイ・コミットの前には `git status` と `git diff` で、自分の意図した変更が作業ツリーに残っているかを確認する。別セッションの書き換えで自分の変更が消えているときは、勝手に再適用せず、差分を示してユーザーに確認する
- 「反映されていない」ように見えたときは、稼働中サーバーの応答とディスクのファイルを比べて切り分ける。ディスクにあり応答にないなら再ビルド漏れ、ディスクにないなら並行セッションによる上書きが疑われる
