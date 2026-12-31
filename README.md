# kagi-news-ja

Kagi News を Mac 上で取得し、Apple Intelligence（Foundation Models）のローカル LLM で英日翻訳して、tailnet 内のスマホから PWA として読む、個人ユースのツールです。Kagi News は 1 日 1 回（正午 UTC 頃）更新されるため（[Kagi News 公式ドキュメント](https://help.kagi.com/kagi/news)）、このツールも Kagi News の取得と翻訳をその更新直後に行います。Kagi News とは別の出所として、[社説読み比べサイト（shasetsu.jp）](https://shasetsu.jp/)のその日の社説もカテゴリの 1 つとして取得できます（[ADR-0006](docs/adr/0006-shasetsu-source.md)）。

## しくみ

1. 常駐サーバー（`kagi-news-ja-server`）が `refresh_times`（既定は毎日 0:30 ローカル時刻）に取得と翻訳を実行する
2. news.kagi.com の認証不要の公開 JSON からニュースを取得し、SQLite に保存する。`"source": "shasetsu"` のカテゴリは、shasetsu.jp の日次ページから自前で取得する
3. `fm` CLI（macOS 26+ に同梱の端末内モデル）で見出しと要約を英日翻訳する
4. 常駐サーバー（ポート 8438）が翻訳済みデータを配信し、`tailscale serve` 経由でスマホの PWA から読む

翻訳対象は Kagi が作成した見出し（`title`）と要約（`short_summary`）のみです。理由: 端末内モデルは低速なため、記事本文までは翻訳せず、原文は各社サイトへのリンクで読みます。

## リポジトリ構成

| パス | 役割 |
| --- | --- |
| `cmd/kagi-news-ja/` | エントリポイント。フラグ処理とサーバーの起動だけを持つ |
| `internal/kaginews/` | サーバー本体。取得・翻訳・保存・配信を 1 パッケージにまとめている |
| `internal/kaginews/web/` | PWA の静的ファイル。`go:embed` でバイナリに埋め込む |
| `tests/` | PWA 側のテスト（vitest）。埋め込み対象の外に置く |
| `scripts/` | launchd への登録とスモーク確認 |

## 必要なもの

- macOS 26+ かつ Apple Silicon で、Apple Intelligence が有効な Mac
- Go 1.27+（[mise](https://mise.jdx.dev/) を使う場合は `.mise.toml` が Go 1.27 と Node 26 を固定する）
- `sudo fm license` を実行して Foundation Models CLI の利用規約に同意済みであること

## 起動する

1. `go build -o kagi-news-ja-server ./cmd/kagi-news-ja` でビルドする
2. `./kagi-news-ja-server` でサーバーを起動する（`http://127.0.0.1:8438`）
3. `tailscale serve --bg --https=8443 8438` で別ポートの HTTPS として公開する。理由: PWA のホーム画面追加は HTTPS が必要なため。Android Chrome は PWA を origin 単位で扱うので、同じノードの root（443、例: workout-log）にパス違いで追加すると別アプリとして認識されない。ポート違いは別 origin になるため、ここでは 8443 を使う
4. スマホのブラウザで `https://<Mac名>.<tailnet名>.ts.net:8443/` を開き、ホーム画面に追加する

初回の取得と翻訳は `./kagi-news-ja-server -refresh` で手動実行できます（初期カテゴリ 7 つで約 10 分かかります）。

## 毎日自動更新する

`scripts/install-launchd.sh` を実行すると、常駐サーバー 1 プロセスが launchd に登録されます。サーバーは起動直後に 1 回、その後は `config.json` の `refresh_times`（未指定なら毎日 0:30 ローカル時刻）に取得と翻訳を実行します。既定時刻の理由: Kagi News の更新は正午 UTC 頃に始まり、翌日の更新まで内容が変わらないため、深夜の実行でも同じバッチを翻訳できます。shasetsu.jp の日次ページは日中に逐次更新されるため、そのソースを使うカテゴリがあるときは `refresh_times` に 18:30 などを足します。

実行バイナリ・config・DB・ログは `~/Library/Application Support/kagi-news-ja/` に置かれます。理由: launchd から `~/Documents` 下のバイナリを直接起動すると、macOS の書類フォルダアクセス許可（TCC）でプロセスが無言でブロックされることがあるためです。`config.json` を変えたら install スクリプトを再実行すると反映されます。`internal/kaginews/web/` 配下の PWA 側の変更も `go:embed` でバイナリに埋め込まれるため、同様に install スクリプトの再実行で反映します。

更新実行は冪等です。取得したバッチの timestamp が前回と同じなら何もせず終了するため、Mac がスリープして実行時刻を逃しても、起床後の実行で取りこぼしなく回収できます。

## カテゴリを変える

`config.json` の `categories` を編集します。カテゴリの追加・削除はこのファイルの変更だけで済みます。

```json
{ "name": "AI", "file": "ai.json", "translate": true }
```

`translate` を `false` にすると翻訳せずそのまま表示します。日本語で書かれているカテゴリ（例: Japan）はこの設定にします。全カテゴリの一覧は `https://news.kagi.com/kite.json` で確認できます。

Kagi News 以外の出所をカテゴリにしたいときは `source` を指定します。現在は shasetsu.jp だけが使えます。

```json
{ "name": "社説", "file": "shasetsu.json", "translate": false, "source": "shasetsu" }
```

## API

| パス | メソッド | 役割 |
| --- | --- | --- |
| `/api/categories` | GET | カテゴリ一覧と最新バッチの状態 |
| `/api/batch/{category.json}` | GET | 指定カテゴリの最新バッチ（翻訳済みを含む） |
| `/api/refresh` | POST | 取得と翻訳をバックグラウンドで開始する |
| `/api/status` | GET | 更新処理の実行状態 |

## スコープと制約

- 個人ユースです。アクセスは tailnet 内のみで、インターネットには公開しません
- 新しいバッチの翻訳が終わるまで、その記事は英語のまま「未翻訳」印付きで表示されます
- Kagi News 公開 JSON のフォーマット変更には、未知フィールドの無視と壊れたバッチのスキップで対応します
