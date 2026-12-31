package kaginews

import (
	"path/filepath"
	"testing"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenDB: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func sampleBatch(ts int64) *KagiBatch {
	return &KagiBatch{
		Category:  "world",
		Timestamp: ts,
		Clusters: []KagiCluster{
			{ClusterNumber: 1, Title: "T1", ShortSummary: "S1", Articles: []Article{
				{Title: "a", Link: "https://x.example/1", Domain: "x.example", Date: "2026-01-01"},
			}},
			{ClusterNumber: 2, Title: "T2", ShortSummary: "S2"},
		},
	}
}

func TestStoreEmptyState(t *testing.T) {
	s := openTestStore(t)
	if ts, err := s.LatestBatchTimestamp("world"); err != nil || ts != 0 {
		t.Errorf("LatestBatchTimestamp on empty store = %d, %v; want 0, nil", ts, err)
	}
	clusters, id, err := s.LatestClusters("world")
	if err != nil || clusters != nil || id != 0 {
		t.Errorf("LatestClusters on empty store = %v, %d, %v; want nil, 0, nil", clusters, id, err)
	}
	if v, err := s.LatestChaos(); err != nil || v != nil {
		t.Errorf("LatestChaos on empty store = %v, %v; want nil, nil", v, err)
	}
}

func sampleChaos(lastUpdated string) *ChaosIndex {
	return &ChaosIndex{
		Score:       62,
		Description: "The main driver is the U.S. strike.",
		LastUpdated: lastUpdated,
		Drivers: []ChaosDriver{
			{Title: "Driver one", URL: "/world/x"},
			{Title: "Driver two", URL: "https://absolute.example/y"},
		},
	}
}

func TestStoreSaveAndReadBackChaos(t *testing.T) {
	s := openTestStore(t)
	saved, err := s.SaveChaos(sampleChaos("2026-12-30T12:00:11Z"))
	if err != nil || !saved {
		t.Fatalf("SaveChaos = %v, %v; want true", saved, err)
	}
	// 同じ last_updated は no-op（翻訳済みでも上書きしない）
	if err := s.MarkChaosTranslated("日本語の説明"); err != nil {
		t.Fatalf("MarkChaosTranslated: %v", err)
	}
	if saved, err := s.SaveChaos(sampleChaos("2026-12-30T12:00:11Z")); err != nil || saved {
		t.Fatalf("SaveChaos (same) = %v, %v; want false", saved, err)
	}
	v, err := s.LatestChaos()
	if err != nil {
		t.Fatalf("LatestChaos: %v", err)
	}
	if v.Score != 62 || v.DescriptionJa != "日本語の説明" || !v.Translated {
		t.Errorf("unexpected view: %+v", v)
	}
	// ドライバーの相対パスは絶対 URL に補完される
	if v.Drivers[0].URL != "https://news.kagi.com/world/x" {
		t.Errorf("relative driver URL = %q", v.Drivers[0].URL)
	}
	if v.Drivers[1].URL != "https://absolute.example/y" {
		t.Errorf("absolute driver URL = %q", v.Drivers[1].URL)
	}
}

func TestStoreNewChaosResetsTranslation(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.SaveChaos(sampleChaos("2026-12-30T12:00:11Z")); err != nil {
		t.Fatalf("SaveChaos: %v", err)
	}
	if err := s.MarkChaosTranslated("旧日の説明"); err != nil {
		t.Fatalf("MarkChaosTranslated: %v", err)
	}
	saved, err := s.SaveChaos(sampleChaos("2026-12-31T12:00:11Z"))
	if err != nil || !saved {
		t.Fatalf("SaveChaos (new day) = %v, %v; want true", saved, err)
	}
	v, err := s.LatestChaos()
	if err != nil {
		t.Fatalf("LatestChaos: %v", err)
	}
	if v.Translated || v.DescriptionJa != "" {
		t.Errorf("translation not reset: %+v", v)
	}
}

func TestStoreChaosTranslationLifecycle(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.SaveChaos(sampleChaos("2026-12-30T12:00:11Z")); err != nil {
		t.Fatalf("SaveChaos: %v", err)
	}
	p, err := s.UntranslatedChaos()
	if err != nil || p == nil {
		t.Fatalf("UntranslatedChaos = %v, %v; want pending", p, err)
	}
	if p.Description != "The main driver is the U.S. strike." {
		t.Errorf("pending description = %q", p.Description)
	}
	if err := s.MarkChaosTranslated("日本語の説明"); err != nil {
		t.Fatalf("MarkChaosTranslated: %v", err)
	}
	if p, err := s.UntranslatedChaos(); err != nil || p != nil {
		t.Fatalf("UntranslatedChaos after save = %v, %v; want nil", p, err)
	}
	// 見切りカウンタが上限に達すると未翻訳でも拾わない
	if _, err := s.SaveChaos(sampleChaos("2026-12-31T12:00:11Z")); err != nil {
		t.Fatalf("SaveChaos: %v", err)
	}
	for i := 0; i < maxTranslateAttempts; i++ {
		if err := s.MarkChaosFailed(); err != nil {
			t.Fatalf("MarkChaosFailed: %v", err)
		}
	}
	if p, err := s.UntranslatedChaos(); err != nil || p != nil {
		t.Fatalf("UntranslatedChaos after cap = %v, %v; want nil", p, err)
	}
	// バックフィルはカウンタをリセットする
	if err := s.ClearAttempts(); err != nil {
		t.Fatalf("ClearAttempts: %v", err)
	}
	if p, err := s.UntranslatedChaos(); err != nil || p == nil {
		t.Fatalf("UntranslatedChaos after backfill reset = %v, %v; want pending", p, err)
	}
}

func TestStoreInsertAndReadBack(t *testing.T) {
	s := openTestStore(t)
	batch := sampleBatch(1700000000)
	raws := []string{`{"cluster_number":1,"title":"T1","short_summary":"S1","articles":[{"title":"a","link":"https://x.example/1","domain":"x.example","date":"2026-01-01"}]}`}

	if id, err := s.InsertBatch("world", batch, raws); err != nil || id == 0 {
		t.Fatalf("InsertBatch = %d, %v; want id > 0", id, err)
	}
	if ts, err := s.LatestBatchTimestamp("world"); err != nil || ts != 1700000000 {
		t.Errorf("LatestBatchTimestamp = %d, %v; want 1700000000", ts, err)
	}
	clusters, _, err := s.LatestClusters("world")
	if err != nil {
		t.Fatalf("LatestClusters: %v", err)
	}
	if len(clusters) != 2 {
		t.Fatalf("want 2 clusters, got %d", len(clusters))
	}
	first := clusters[0]
	if first.ClusterNumber != 1 || first.Title != "T1" || first.TitleJa != "" || first.Translated {
		t.Errorf("unexpected first view: %+v", first)
	}
	// raw から記事一覧が復元されること
	if len(first.Articles) != 1 || first.Articles[0].Domain != "x.example" {
		t.Errorf("articles not parsed from raw: %+v", first.Articles)
	}
}

func TestStoreInsertBatchIsIdempotent(t *testing.T) {
	s := openTestStore(t)
	if id, err := s.InsertBatch("world", sampleBatch(1700000000), nil); err != nil || id == 0 {
		t.Fatalf("first InsertBatch = %d, %v", id, err)
	}
	// 同一 (category, batch_ts) の再挿入は no-op になること
	id, err := s.InsertBatch("world", sampleBatch(1700000000), nil)
	if err != nil {
		t.Fatalf("second InsertBatch: %v", err)
	}
	if id != 0 {
		t.Errorf("re-insert returned id %d, want 0 (no-op)", id)
	}
	clusters, _, err := s.LatestClusters("world")
	if err != nil || len(clusters) != 2 {
		t.Fatalf("clusters after re-insert = %d, %v; want 2", len(clusters), err)
	}
	if clusters[0].Title != "T1" {
		t.Errorf("original cluster overwritten: %q", clusters[0].Title)
	}
}

func TestStoreNewBatchSupersedesLatest(t *testing.T) {
	s := openTestStore(t)
	if id, err := s.InsertBatch("world", sampleBatch(1700000000), nil); err != nil || id == 0 {
		t.Fatalf("first InsertBatch = %d, %v", id, err)
	}
	newer := sampleBatch(1700086400)
	newer.Clusters = newer.Clusters[:1] // 1 クラスタだけの新しいバッチ
	if id, err := s.InsertBatch("world", newer, nil); err != nil || id == 0 {
		t.Fatalf("second InsertBatch = %d, %v", id, err)
	}
	if ts, err := s.LatestBatchTimestamp("world"); err != nil || ts != 1700086400 {
		t.Errorf("LatestBatchTimestamp = %d, %v; want 1700086400", ts, err)
	}
	clusters, batchID, err := s.LatestClusters("world")
	if err != nil || len(clusters) != 1 {
		t.Fatalf("LatestClusters = %d clusters, %v; want 1", len(clusters), err)
	}
	// 未翻訳列挙は最新バッチに限られる(旧バッチの未翻訳を含まない)
	pending, err := s.UntranslatedClusters(batchID)
	if err != nil || len(pending) != 1 {
		t.Errorf("UntranslatedClusters = %d, %v; want 1", len(pending), err)
	}
	if n, err := s.PendingCount("world"); err != nil || n != 1 {
		t.Errorf("PendingCount = %d, %v; want 1", n, err)
	}
}

func TestStoreMarkTranslated(t *testing.T) {
	s := openTestStore(t)
	if id, err := s.InsertBatch("world", sampleBatch(1700000000), nil); err != nil || id == 0 {
		t.Fatalf("InsertBatch = %d, %v", id, err)
	}
	pending, err := s.UntranslatedClusters(1)
	if err != nil || len(pending) != 2 {
		t.Fatalf("UntranslatedClusters = %d, %v; want 2", len(pending), err)
	}
	if err := s.MarkTranslated(pending[0].ID, "タイトル1", "要約1"); err != nil {
		t.Fatalf("MarkTranslated: %v", err)
	}
	clusters, _, err := s.LatestClusters("world")
	if err != nil || len(clusters) != 2 {
		t.Fatalf("LatestClusters = %d, %v", len(clusters), err)
	}
	if !clusters[0].Translated || clusters[0].TitleJa != "タイトル1" || clusters[0].SummaryJa != "要約1" {
		t.Errorf("translated view not reflected: %+v", clusters[0])
	}
	if clusters[1].Translated {
		t.Errorf("cluster 2 should be untranslated")
	}
	// 未翻訳は残り 1 件になる
	if n, err := s.PendingCount("world"); err != nil || n != 1 {
		t.Errorf("PendingCount = %d, %v; want 1", n, err)
	}
}

func TestStoreEmptyTranslationIsUntranslated(t *testing.T) {
	s := openTestStore(t)
	if id, err := s.InsertBatch("world", sampleBatch(1700000000), nil); err != nil || id == 0 {
		t.Fatalf("InsertBatch = %d, %v", id, err)
	}
	// 空文字の翻訳が保存された場合も、未翻訳（英語表示のまま）として扱う
	pending, err := s.UntranslatedClusters(1)
	if err != nil || len(pending) != 2 {
		t.Fatalf("UntranslatedClusters = %d, %v; want 2", len(pending), err)
	}
	if err := s.MarkTranslated(pending[0].ID, "", ""); err != nil {
		t.Fatalf("MarkTranslated: %v", err)
	}
	if got, err := s.UntranslatedClusters(1); err != nil || len(got) != 2 {
		t.Errorf("UntranslatedClusters = %d, %v; want 2", len(got), err)
	}
	if n, err := s.PendingCount("world"); err != nil || n != 2 {
		t.Errorf("PendingCount = %d, %v; want 2", n, err)
	}
	if all, err := s.UntranslatedAll(nil); err != nil || len(all) != 2 {
		t.Errorf("UntranslatedAll = %d, %v; want 2", len(all), err)
	}
	clusters, _, err := s.LatestClusters("world")
	if err != nil || len(clusters) != 2 {
		t.Fatalf("LatestClusters = %d, %v", len(clusters), err)
	}
	if clusters[0].Translated {
		t.Errorf("empty translation should not count as Translated")
	}
}

func TestStoreAttemptsCapExcludesCluster(t *testing.T) {
	s := openTestStore(t)
	if id, err := s.InsertBatch("world", sampleBatch(1700000000), nil); err != nil || id == 0 {
		t.Fatalf("InsertBatch = %d, %v", id, err)
	}
	pending, err := s.UntranslatedClusters(1)
	if err != nil || len(pending) != 2 {
		t.Fatalf("UntranslatedClusters = %d, %v; want 2", len(pending), err)
	}
	// 上限回数失敗したクラスタは自動リトライの対象から外れる
	for i := 0; i < maxTranslateAttempts; i++ {
		if err := s.MarkFailed(pending[0].ID); err != nil {
			t.Fatalf("MarkFailed: %v", err)
		}
	}
	if got, err := s.UntranslatedClusters(1); err != nil || len(got) != 1 {
		t.Errorf("UntranslatedClusters = %d, %v; want 1", len(got), err)
	}
	if all, err := s.UntranslatedAll(nil); err != nil || len(all) != 1 {
		t.Errorf("UntranslatedAll = %d, %v; want 1", len(all), err)
	}
	if n, err := s.PendingCount("world"); err != nil || n != 1 {
		t.Errorf("PendingCount = %d, %v; want 1", n, err)
	}
	// backfill はカウンタをリセットして全件もう一度試す
	if err := s.ClearAttempts(); err != nil {
		t.Fatalf("ClearAttempts: %v", err)
	}
	if got, err := s.UntranslatedClusters(1); err != nil || len(got) != 2 {
		t.Errorf("UntranslatedClusters after ClearAttempts = %d, %v; want 2", len(got), err)
	}
}

func TestStoreUntranslatedAllSpansBatches(t *testing.T) {
	s := openTestStore(t)
	// world バッチを 2 回(旧・新)投入し、tech バッチも 1 回入れる
	if id, err := s.InsertBatch("world", sampleBatch(1700000000), nil); err != nil || id == 0 {
		t.Fatalf("first InsertBatch = %d, %v", id, err)
	}
	newer := sampleBatch(1700086400)
	newer.Clusters = newer.Clusters[:1]
	if id, err := s.InsertBatch("world", newer, nil); err != nil || id == 0 {
		t.Fatalf("second InsertBatch = %d, %v", id, err)
	}
	tech := sampleBatch(1700000001)
	tech.Category = "tech"
	tech.Clusters = tech.Clusters[:1]
	if id, err := s.InsertBatch("tech", tech, nil); err != nil || id == 0 {
		t.Fatalf("tech InsertBatch = %d, %v", id, err)
	}
	// 1 件だけ翻訳済みにする
	first, err := s.UntranslatedClusters(1)
	if err != nil || len(first) != 2 {
		t.Fatalf("UntranslatedClusters = %d, %v; want 2", len(first), err)
	}
	if err := s.MarkTranslated(first[0].ID, "タイトル", "要約"); err != nil {
		t.Fatalf("MarkTranslated: %v", err)
	}

	// 全バッチ横断で未翻訳が列挙される(旧バッチ 1 + 新バッチ 1 + tech 1)
	all, err := s.UntranslatedAll(nil)
	if err != nil {
		t.Fatalf("UntranslatedAll: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("UntranslatedAll = %d, %v; want 3", len(all), err)
	}
	if all[0].ID >= all[1].ID {
		t.Errorf("UntranslatedAll should be ordered by id: %d, %d", all[0].ID, all[1].ID)
	}

	// 除外カテゴリ(file 名)の指定で tech を外せる
	filtered, err := s.UntranslatedAll([]string{"tech"})
	if err != nil || len(filtered) != 2 {
		t.Fatalf("UntranslatedAll(exclude tech) = %d, %v; want 2", len(filtered), err)
	}
	if filtered[0].Title != "T2" { // 旧バッチの未翻訳クラスタ
		t.Errorf("unexpected cluster: %+v", filtered[0])
	}
}

func TestReadStateMerge(t *testing.T) {
	s := openTestStore(t)

	// 未保存カテゴリは空状態
	st, err := s.GetReadState("world.json")
	if err != nil {
		t.Fatalf("GetReadState: %v", err)
	}
	if st.BatchTs != 0 || len(st.Read) != 0 {
		t.Errorf("empty state = %+v, want batch 0 / no reads", st)
	}

	// 新規保存
	st, err = s.MergeReadState("world.json", 1700000000, []int{1, 2})
	if err != nil {
		t.Fatalf("MergeReadState: %v", err)
	}
	if st.BatchTs != 1700000000 || len(st.Read) != 2 {
		t.Errorf("first merge = %+v, want 2 reads", st)
	}

	// 同一バッチは和集合。片端末の既読がもう片端末で消えないこと
	st, err = s.MergeReadState("world.json", 1700000000, []int{2, 3})
	if err != nil {
		t.Fatalf("MergeReadState(same batch): %v", err)
	}
	if st.BatchTs != 1700000000 || len(st.Read) != 3 {
		t.Errorf("same batch merge = %+v, want union of 3", st)
	}

	// 古いバッチの送信は無視される
	st, err = s.MergeReadState("world.json", 1600000000, []int{9})
	if err != nil {
		t.Fatalf("MergeReadState(older batch): %v", err)
	}
	if st.BatchTs != 1700000000 || len(st.Read) != 3 {
		t.Errorf("older batch merge = %+v, want unchanged", st)
	}

	// 新しいバッチは置き換わる(旧バッチの番号は無意味になる)
	st, err = s.MergeReadState("world.json", 1800000000, []int{1})
	if err != nil {
		t.Fatalf("MergeReadState(newer batch): %v", err)
	}
	if st.BatchTs != 1800000000 || len(st.Read) != 1 || st.Read[0] != 1 {
		t.Errorf("newer batch merge = %+v, want replaced", st)
	}

	// 再取得で同じ結果が返ること
	st, err = s.GetReadState("world.json")
	if err != nil {
		t.Fatalf("GetReadState: %v", err)
	}
	if st.BatchTs != 1800000000 || len(st.Read) != 1 {
		t.Errorf("read back = %+v", st)
	}
}
