package kaginews

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newTestServer builds a server over an empty temp store and serves it on an
// httptest listener. The Translator is the real FMTranslator, but refresh is
// never triggered in these tests.
func newTestServer(t *testing.T, basePath string) *httptest.Server {
	t.Helper()
	store := openTestStore(t)
	cfg := &Config{
		Port:     0,
		DBPath:   filepath.Join(t.TempDir(), "unused.db"),
		BasePath: basePath,
		Categories: []Category{
			{Name: "World", File: "world.json", Translate: true},
			{Name: "Japan", File: "japan.json", Translate: false},
		},
	}
	ts := httptest.NewServer(NewServer(cfg, store))
	t.Cleanup(ts.Close)
	return ts
}

// fakeTranslator counts Translate calls and always succeeds (or always
// fails with err) without touching any model.
type fakeTranslator struct {
	title, summary string
	calls          int
	err            error
}

func (f *fakeTranslator) Translate(ctx context.Context, title, summary string) (string, string, error) {
	f.calls++
	if f.err != nil {
		return "", "", f.err
	}
	return f.title, f.summary, nil
}

func TestCatchUpTranslatesOldBatchLeftovers(t *testing.T) {
	s := openTestStore(t)
	// 旧バッチに未翻訳が 2 件、新バッチに 1 件ある状態を作る
	if id, err := s.InsertBatch("world", sampleBatch(1700000000), nil); err != nil || id == 0 {
		t.Fatalf("first InsertBatch = %d, %v", id, err)
	}
	oldPending, err := s.UntranslatedClusters(1)
	if err != nil || len(oldPending) != 2 {
		t.Fatalf("old UntranslatedClusters = %d, %v; want 2", len(oldPending), err)
	}
	newer := sampleBatch(1700086400)
	newer.Clusters = newer.Clusters[:1]
	if id, err := s.InsertBatch("world", newer, nil); err != nil || id == 0 {
		t.Fatalf("second InsertBatch = %d, %v", id, err)
	}

	trans := &fakeTranslator{title: "見出し", summary: "本文"}
	translated, failures, _ := translateCatchUp(s, &TranslatorPair{Primary: trans}, nil, catchUpLimit)
	// 旧バッチ 2 件 + 新バッチ 1 件、合計 3 件が巻き取られる
	if translated != 3 || failures != 0 {
		t.Errorf("translateCatchUp = (%d, %d); want (3, 0)", translated, failures)
	}
	pending, err := s.UntranslatedAll(nil)
	if err != nil || len(pending) != 0 {
		t.Errorf("UntranslatedAll after catch-up = %d, %v; want 0", len(pending), err)
	}
}

func TestCatchUpStopsAfterLimit(t *testing.T) {
	s := openTestStore(t)
	batch := sampleBatch(1700000000)
	batch.Clusters = append(batch.Clusters,
		KagiCluster{ClusterNumber: 3, Title: "T3", ShortSummary: "S3"},
		KagiCluster{ClusterNumber: 4, Title: "T4", ShortSummary: "S4"})
	if id, err := s.InsertBatch("world", batch, nil); err != nil || id == 0 {
		t.Fatalf("InsertBatch = %d, %v", id, err)
	}

	trans := &fakeTranslator{title: "見出し", summary: "本文"}
	translated, failures, _ := translateCatchUp(s, &TranslatorPair{Primary: trans}, nil, 2)
	if translated != 2 || failures != 0 {
		t.Errorf("translateCatchUp = (%d, %d); want (2, 0)", translated, failures)
	}
	if trans.calls != 2 {
		t.Errorf("Translate calls = %d; want 2", trans.calls)
	}
}

func TestCatchUpStopsAfterThreeConsecutiveFailures(t *testing.T) {
	s := openTestStore(t)
	batch := sampleBatch(1700000000)
	for i := 3; i <= 5; i++ {
		batch.Clusters = append(batch.Clusters,
			KagiCluster{ClusterNumber: i, Title: string(rune('A' + i)), ShortSummary: "S"})
	}
	if id, err := s.InsertBatch("world", batch, nil); err != nil || id == 0 {
		t.Fatalf("InsertBatch = %d, %v", id, err)
	}

	// 常に失敗する翻訳者。フォールバックがないので 3 連続失敗で打ち切ること
	trans := &fakeTranslator{err: errors.New("boom")}
	translated, failures, _ := translateCatchUp(s, &TranslatorPair{Primary: trans}, nil, catchUpLimit)
	if translated != 0 || failures != 3 {
		t.Errorf("translateCatchUp = (%d, %d); want (0, 3)", translated, failures)
	}
	if trans.calls != 3 {
		t.Errorf("Translate calls = %d; want 3", trans.calls)
	}
}

func TestCatchUpExcludesNonTranslatedCategories(t *testing.T) {
	s := openTestStore(t)
	if id, err := s.InsertBatch("japan", sampleBatch(1700000000), nil); err != nil || id == 0 {
		t.Fatalf("InsertBatch = %d, %v", id, err)
	}

	trans := &fakeTranslator{title: "見出し", summary: "本文"}
	translated, failures, _ := translateCatchUp(s, &TranslatorPair{Primary: trans}, []string{"japan"}, catchUpLimit)
	if translated != 0 || failures != 0 || trans.calls != 0 {
		t.Errorf("translateCatchUp = (%d, %d), calls %d; want no-op", translated, failures, trans.calls)
	}
}

func TestTranslateSweepTranslatesPending(t *testing.T) {
	s := openTestStore(t)
	// 旧バッチ 2 件 + 新バッチ 1 件の未翻訳を作る
	if id, err := s.InsertBatch("world", sampleBatch(1700000000), nil); err != nil || id == 0 {
		t.Fatalf("first InsertBatch = %d, %v", id, err)
	}
	newer := sampleBatch(1700086400)
	newer.Clusters = newer.Clusters[:1]
	if id, err := s.InsertBatch("world", newer, nil); err != nil || id == 0 {
		t.Fatalf("second InsertBatch = %d, %v", id, err)
	}

	cfg := &Config{DBPath: filepath.Join(t.TempDir(), "unused.db")}
	trans := &fakeTranslator{title: "見出し", summary: "本文"}
	out := RunTranslateOnly(cfg, s, &TranslatorPair{Primary: trans})
	if out == "" {
		t.Fatal("sweep should report work done")
	}
	if !strings.Contains(out, "translated 3 clusters") {
		t.Errorf("report = %q; want 3 translated", out)
	}
	if all, err := s.UntranslatedAll(nil); err != nil || len(all) != 0 {
		t.Errorf("UntranslatedAll after sweep = %d, %v; want 0", len(all), err)
	}
}

func TestTranslateSweepSkipsCappedCluster(t *testing.T) {
	s := openTestStore(t)
	if id, err := s.InsertBatch("world", sampleBatch(1700000000), nil); err != nil || id == 0 {
		t.Fatalf("InsertBatch = %d, %v", id, err)
	}
	pending, err := s.UntranslatedClusters(1)
	if err != nil || len(pending) != 2 {
		t.Fatalf("UntranslatedClusters = %d, %v; want 2", len(pending), err)
	}
	// 1 件は見切り済み、もう 1 件だけが掃除対象になること
	for i := 0; i < maxTranslateAttempts; i++ {
		if err := s.MarkFailed(pending[0].ID); err != nil {
			t.Fatalf("MarkFailed: %v", err)
		}
	}

	cfg := &Config{DBPath: filepath.Join(t.TempDir(), "unused.db")}
	trans := &fakeTranslator{title: "見出し", summary: "本文"}
	if out := RunTranslateOnly(cfg, s, &TranslatorPair{Primary: trans}); !strings.Contains(out, "translated 1 clusters") {
		t.Errorf("report = %q; want 1 translated", out)
	}
	if trans.calls != 1 {
		t.Errorf("Translate calls = %d; want 1", trans.calls)
	}
}

func TestTranslateSweepSilentWhenNothingPending(t *testing.T) {
	s := openTestStore(t)
	cfg := &Config{DBPath: filepath.Join(t.TempDir(), "unused.db")}
	trans := &fakeTranslator{title: "見出し", summary: "本文"}
	if out := RunTranslateOnly(cfg, s, &TranslatorPair{Primary: trans}); out != "" {
		t.Errorf("report = %q; want empty", out)
	}
	if trans.calls != 0 {
		t.Errorf("Translate calls = %d; want 0", trans.calls)
	}
}

func TestServerCategories(t *testing.T) {
	ts := newTestServer(t, "")
	resp, err := http.Get(ts.URL + "/api/categories")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body := readAll(t, resp)
	for _, want := range []string{`"name":"World"`, `"name":"Japan"`, `"batch_ts":0`} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %s: %s", want, body)
		}
	}
}

func TestServerBatchEmptyAndUnknown(t *testing.T) {
	ts := newTestServer(t, "")
	resp, err := http.Get(ts.URL + "/api/batch/world.json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if body := readAll(t, resp); strings.TrimSpace(body) != "[]" {
		t.Errorf("empty store batch = %q, want []", body)
	}

	if resp2, err := http.Get(ts.URL + "/api/batch/unknown.json"); err != nil {
		t.Fatal(err)
	} else {
		defer resp2.Body.Close()
		if resp2.StatusCode != http.StatusNotFound {
			t.Errorf("unknown category status = %d, want 404", resp2.StatusCode)
		}
	}
}

func TestServerStaticFiles(t *testing.T) {
	ts := newTestServer(t, "")
	checks := []struct{ path, want string }{
		{"/", `<html lang="ja">`},
		{"/static/app.js", `'use strict'`},
		{"/static/sw.js", `kagi-news-v`},
	}
	for _, c := range checks {
		resp, err := http.Get(ts.URL + c.path)
		if err != nil {
			t.Fatal(err)
		}
		body := readAll(t, resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s status = %d, want 200", c.path, resp.StatusCode)
			continue
		}
		if !strings.Contains(body, c.want) {
			t.Errorf("%s missing %q", c.path, c.want)
		}
	}

	if resp, err := http.Get(ts.URL + "/no-such-file"); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("unknown path status = %d, want 404", resp.StatusCode)
		}
	}
}

func TestServerChaosEmptyAndStored(t *testing.T) {
	store := openTestStore(t)

	// 空のときは null（UI は非表示にする）
	cfg := &Config{
		Port:       0,
		DBPath:     filepath.Join(t.TempDir(), "unused.db"),
		Categories: []Category{{Name: "World", File: "world.json", Translate: true}},
	}
	ts := httptest.NewServer(NewServer(cfg, store))
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/api/chaos")
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(body) != "null" {
		t.Errorf("empty /api/chaos = %d, %q", resp.StatusCode, body)
	}

	// 保存済みのときはスコア・日本語説明・ドライバーの絶対 URL を返す
	if _, err := store.SaveChaos(sampleChaos("2026-12-30T12:00:11Z")); err != nil {
		t.Fatalf("SaveChaos: %v", err)
	}
	if err := store.MarkChaosTranslated("キューバへの攻撃が主因。"); err != nil {
		t.Fatalf("MarkChaosTranslated: %v", err)
	}
	resp, err = http.Get(ts.URL + "/api/chaos")
	if err != nil {
		t.Fatal(err)
	}
	body = readAll(t, resp)
	resp.Body.Close()
	for _, want := range []string{
		`"score":62`,
		`"description_ja":"キューバへの攻撃が主因。"`,
		`"translated":true`,
		`"url":"https://news.kagi.com/world/x"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %s: %s", want, body)
		}
	}
}

func TestTranslateChaosWithChain(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.SaveChaos(sampleChaos("2026-12-30T12:00:11Z")); err != nil {
		t.Fatalf("SaveChaos: %v", err)
	}

	// primary が成功するときはフォールバックを使わない
	primary := &fakeTranslator{title: "見出し", summary: "日本語の説明"}
	if line := translateChaos(s, &TranslatorPair{Primary: primary}); !strings.Contains(line, "translated") {
		t.Errorf("report = %q; want translated", line)
	}
	v, err := s.LatestChaos()
	if err != nil {
		t.Fatal(err)
	}
	if v.DescriptionJa != "日本語の説明" || !v.Translated {
		t.Errorf("unexpected view: %+v", v)
	}
	if p, _ := s.UntranslatedChaos(); p != nil {
		t.Errorf("pending remains: %+v", p)
	}

	// primary が失敗するときは fallback が拾う
	if _, err := s.SaveChaos(sampleChaos("2026-12-31T12:00:11Z")); err != nil {
		t.Fatalf("SaveChaos: %v", err)
	}
	bad := &fakeTranslator{err: errors.New("refused")}
	good := &fakeTranslator{title: "見出し", summary: "フォールバックの説明"}
	if line := translateChaos(s, &TranslatorPair{Primary: bad, Fallback: good}); !strings.Contains(line, "translated") {
		t.Errorf("report = %q; want translated via fallback", line)
	}
	v, err = s.LatestChaos()
	if err != nil {
		t.Fatal(err)
	}
	if v.DescriptionJa != "フォールバックの説明" {
		t.Errorf("fallback translation not saved: %+v", v)
	}

	// 両方失敗したときは見切りカウンタが進む
	if _, err := s.SaveChaos(sampleChaos("2027-01-01T12:00:11Z")); err != nil {
		t.Fatalf("SaveChaos: %v", err)
	}
	bothBad := &TranslatorPair{Primary: bad, Fallback: bad}
	for i := 0; i < maxTranslateAttempts; i++ {
		if line := translateChaos(s, bothBad); line != "" {
			t.Errorf("report = %q; want empty", line)
		}
	}
	if p, _ := s.UntranslatedChaos(); p != nil {
		t.Errorf("pending remains after cap: %+v", p)
	}
	if _, err := s.SaveChaos(sampleChaos("2027-01-02T12:00:11Z")); err != nil {
		t.Fatalf("SaveChaos: %v", err)
	}
	// 新しい値の保存で見切りカウンタがリセットされ、再び翻訳対象になる
	if p, _ := s.UntranslatedChaos(); p == nil {
		t.Errorf("attempts still capped after new chaos")
	}
}

func TestServerRefreshGetIsNotRouted(t *testing.T) {
	// /api/refresh は POST 専用。GET は静的扱いで 404 になる(誤って fm を
	// 起動させないための保護を、ルーティング側で確かめる)
	ts := newTestServer(t, "")
	resp, err := http.Get(ts.URL + "/api/refresh")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /api/refresh status = %d, want 404", resp.StatusCode)
	}
}

func TestServerBasePath(t *testing.T) {
	ts := newTestServer(t, "/news")

	// prefix 配下の API は動く
	resp, err := http.Get(ts.URL + "/news/api/categories")
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"name":"World"`) {
		t.Errorf("/news/api/categories = %d, %s", resp.StatusCode, body)
	}

	// prefix を剥がした素のパスは 404
	if resp, err := http.Get(ts.URL + "/api/categories"); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("unprefixed path status = %d, want 404", resp.StatusCode)
		}
	}

	// /news は /news/ へリダイレクトする
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	if resp, err := client.Get(ts.URL + "/news"); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
		if resp.StatusCode != http.StatusMovedPermanently {
			t.Errorf("/news status = %d, want 301", resp.StatusCode)
		}
		if loc := resp.Header.Get("Location"); loc != "/news/" {
			t.Errorf("/news Location = %q, want /news/", loc)
		}
	}

	// /news/ で index が取れる
	if resp, err := http.Get(ts.URL + "/news/"); err != nil {
		t.Fatal(err)
	} else {
		body := readAll(t, resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, `<html lang="ja">`) {
			t.Errorf("/news/ = %d, %s", resp.StatusCode, body)
		}
	}

	// prefix の文字列で始まっても一致しないパス (/newsx) は 404
	if resp, err := http.Get(ts.URL + "/newsx"); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("/newsx status = %d, want 404", resp.StatusCode)
		}
	}
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestServerReadSync(t *testing.T) {
	ts := newTestServer(t, "")

	// 未保存カテゴリの取得は空状態
	resp, err := http.Get(ts.URL + "/api/read?category=world.json")
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	resp.Body.Close()
	if !strings.Contains(body, `"batch_ts":0`) {
		t.Errorf("empty read state = %q", body)
	}

	// 未知のカテゴリは 404
	resp2, err := http.Get(ts.URL + "/api/read?category=unknown.json")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Errorf("unknown category status = %d, want 404", resp2.StatusCode)
	}

	// PUT で既読を保存し、別の既読集合で PUT すると和集合でマージされる
	put := func(payload string) string {
		req, err := http.NewRequest(http.MethodPut, ts.URL+"/api/read", strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		r, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("PUT status = %d, want 200", r.StatusCode)
		}
		return readAll(t, r)
	}
	got := put(`{"category":"world.json","batch_ts":1700000000,"read":[1,2]}`)
	if !strings.Contains(got, `"read":[1,2]`) {
		t.Errorf("first PUT response = %q", got)
	}
	got = put(`{"category":"world.json","batch_ts":1700000000,"read":[2,3]}`)
	if !strings.Contains(got, `"read":[1,2,3]`) {
		t.Errorf("union PUT response = %q, want [1,2,3]", got)
	}

	resp3, err := http.Get(ts.URL + "/api/read?category=world.json")
	if err != nil {
		t.Fatal(err)
	}
	body = readAll(t, resp3)
	resp3.Body.Close()
	if !strings.Contains(body, `"read":[1,2,3]`) {
		t.Errorf("read back = %q, want [1,2,3]", body)
	}
}

func TestNextRun(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.Local)
	// 2 つのうち近いほう。10:00 より後は 18:30
	got := nextRun(now, []string{"00:30", "18:30"})
	want := time.Date(2026, 12, 31, 18, 30, 0, 0, time.Local)
	if !got.Equal(want) {
		t.Errorf("nextRun = %v, want %v", got, want)
	}
	// 18:35 なら次は翌日の 00:30
	got = nextRun(time.Date(2026, 12, 31, 18, 35, 0, 0, time.Local), []string{"00:30", "18:30"})
	want = time.Date(2027, 1, 1, 0, 30, 0, 0, time.Local)
	if !got.Equal(want) {
		t.Errorf("nextRun = %v, want %v", got, want)
	}
}
