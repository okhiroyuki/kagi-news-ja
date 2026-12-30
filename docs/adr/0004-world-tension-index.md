# 0004: 世界の緊張指数（chaos index）を取得・翻訳して画面右上に表示する

- Date: 2026-12-31
- Status: 採用

## 背景

Kagi News 本家の画面右上には「World Tension Index」が表示される。その日の World ニュースから算出される 0〜100 の緊張スコアと、要因の英語説明文で構成される。

2026-12-31 の調査で次を確認した。

- 緊張指数は認証不要の公開 API `GET news.kagi.com/api/batches/latest/chaos` で取得できる。応答は `chaosIndex`（スコア）・`chaosDescription`（要因の英語説明）・`chaosLastUpdated`（鮮度を表す日付文字列）・`drivers`（根拠記事の title とパス）を持つ
- このエンドポイントは `/api/batches/{batchId}/chaos` とともに公式 OpenAPI に記載がある。フロントエンド JS はさらに履歴用の `GET /api/chaos/history` を呼ぶが、OpenAPI に未記載のため本実装では使わない
- バッチファイル（`world.json` 等）にこの値は含まれない。OpenAPI も「chaos index は batch 応答に含まれず別計算」と明記している

## 決定

- 取得は日次 refresh の末尾（全カテゴリの fetch・翻訳のあと）に `FetchChaos()` で行い、バッチの世代管理とは独立に保存する
- 鮮度の判定は `chaosLastUpdated` の文字列比較で行う。変化がなければ no-op、変化があれば行を差し替え、日本語訳と見切りカウンタをリセットする。説明文が変わった日に古い訳を表示しないためである
- 保存は SQLite の単一行テーブル `chaos`（`id = 1`）とし、スコア・原文・日本語訳・要因記事 JSON・見切りカウンタを持つ
- 翻訳は既存の `TranslatorPair`（FM → Ollama フォールバック、ADR-0003）を 1 件だけ通す。翻訳器の入力が「見出し+要約」の組のため、説明文を要約側に渡す。失敗はリトライせず毎時の翻訳掃除ループ（ADR-0002）に委ね、見切りはクラスタと同じ `maxTranslateAttempts` で行い `-backfill` でリセットする
- API は `GET /api/chaos` とし、未保存のときは JSON `null` を返す
- UI はヘッダー右上に「緊張指数 62」形式のピルを置き、スコアの段階で色を変える（0〜29 緑、30〜59 橙、60 以上赤）。タップで日本語の説明文と要因記事（本家への絶対 URL）を開閉する。未翻訳のときは英語の説明に「未翻訳」印を付ける
- Service Worker は `/api/chaos` を既存の API キャッシュ経路（stale-while-revalidate）で扱い、activate 時の一括 precache にも含める。オフラインでも最後に取得した緊張指数を読めるようにするためである

## 影響

- 翻訳対象が 1 日 1 件増えるが、クラスタ 1 件分（10〜15 秒）程度で所要時間の増分は軽微である
- `chaos` テーブルは `batches` / `clusters` と参照関係を持たない。バッチ JSON の構造に依存しない別系統のデータになるため、Kagi 側の API が変わったときの影響範囲が分離される
- 要因記事のリンク先は本家 news.kagi.com（外部）とし、アプリ内の該当クラスタへの紐付けは行わない
- 本家はダークモードも持つが、この PWA はライト固定のため色はライトモードの値のみを採用する
