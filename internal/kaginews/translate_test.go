package kaginews

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeFm writes a fake fm CLI that runs the given /bin/sh body and returns
// its path, to be injected into FMTranslator.fmCommand.
func fakeFm(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-fm")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func newTestTranslator(t *testing.T, script string) *FMTranslator {
	t.Helper()
	tr, err := NewFMTranslator()
	if err != nil {
		t.Fatal(err)
	}
	// NewFMTranslator はスキーマ用の一時ディレクトリを作る。テスト後始末をする
	dir := filepath.Dir(tr.schemaPath)
	t.Cleanup(func() { os.RemoveAll(dir) })
	tr.fmCommand = fakeFm(t, script)
	return tr
}

const fakeFmOutput = `printf '{"title":"タイトル","summary":"要約"}'`

func TestFMTranslatorSuccess(t *testing.T) {
	tr := newTestTranslator(t, fakeFmOutput)
	title, summary, err := tr.Translate(context.Background(), "T", "S")
	if err != nil {
		t.Fatalf("Translate: %v", err)
	}
	if title != "タイトル" || summary != "要約" {
		t.Errorf("unexpected output: %q, %q", title, summary)
	}
}

func TestFMTranslatorDoesNotRetryTransientFailure(t *testing.T) {
	// 一時的な失敗でも再試行しない。失敗は次回の掃除ループに委ねる
	counter := filepath.Join(t.TempDir(), "count")
	script := fmt.Sprintf(`
C=$(cat %q 2>/dev/null || echo 0)
C=$((C+1))
echo "$C" > %q
echo "simulated transient failure" >&2
exit 1
`, counter, counter)
	tr := newTestTranslator(t, script)
	_, _, err := tr.Translate(context.Background(), "T", "S")
	if err == nil || !strings.Contains(err.Error(), "fm respond") {
		t.Fatalf("want fm respond error, got %v", err)
	}
	n, _ := os.ReadFile(counter)
	if strings.TrimSpace(string(n)) != "1" {
		t.Errorf("transient failure should not be retried, ran %s times", n)
	}
}

func TestFMTranslatorParseError(t *testing.T) {
	tr := newTestTranslator(t, `printf 'not json'`)
	_, _, err := tr.Translate(context.Background(), "T", "S")
	if err == nil || !strings.Contains(err.Error(), "parse output") {
		t.Errorf("want parse output error, got %v", err)
	}
}

func TestFMTranslatorEmptyOutputIsNotSaved(t *testing.T) {
	tr := newTestTranslator(t, `printf '{"title":"","summary":"要約"}'`)
	_, _, err := tr.Translate(context.Background(), "T", "S")
	if err == nil || !strings.Contains(err.Error(), "empty output") {
		t.Errorf("want empty output error, got %v", err)
	}
}

func TestFMTranslatorContextCanceled(t *testing.T) {
	tr := newTestTranslator(t, `sleep 5`)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, _, err := tr.Translate(ctx, "T", "S")
	if err == nil {
		t.Fatal("want error when the context is canceled")
	}
}

func TestFMTranslatorRefusalIsNotRetried(t *testing.T) {
	// 拒否は恒久的なので再試行せず 1 回で返ることを確かめる
	counter := filepath.Join(t.TempDir(), "count")
	script := fmt.Sprintf(`
C=$(cat %q 2>/dev/null || echo 0)
C=$((C+1))
echo "$C" > %q
echo "Error: The model refused to answer." >&2
exit 1
`, counter, counter)
	tr := newTestTranslator(t, script)
	_, _, err := tr.Translate(context.Background(), "T", "S")
	if err == nil || !errors.Is(err, ErrRefused) {
		t.Fatalf("want ErrRefused, got %v", err)
	}
	n, _ := os.ReadFile(counter)
	if strings.TrimSpace(string(n)) != "1" {
		t.Errorf("refusal should not be retried, ran %s times", n)
	}
}

func TestFMTranslatorTimeoutIsMarked(t *testing.T) {
	// 試行単位のタイムアウトは再試行せず ErrTimeout を付けて返る
	old := fmAttemptTimeout
	fmAttemptTimeout = 50 * time.Millisecond
	t.Cleanup(func() { fmAttemptTimeout = old })
	tr := newTestTranslator(t, `sleep 5`)
	_, _, err := tr.Translate(context.Background(), "T", "S")
	if err == nil || !errors.Is(err, ErrTimeout) {
		t.Fatalf("want ErrTimeout, got %v", err)
	}
}

// countingTranslator records calls and returns canned results, to observe
// how a two-pass translateRun routes clusters.
type countingTranslator struct {
	calls int
	title string
	err   error
}

func (t *countingTranslator) Translate(context.Context, string, string) (string, string, error) {
	t.calls++
	if t.err != nil {
		return "", "", t.err
	}
	return t.title, "要約", nil
}

func TestFMTranslatorEnglishEchoIsRejected(t *testing.T) {
	tr := newTestTranslator(t, `printf '{"title":"British couple jailed in Iran","summary":"Four foreign detainees asked for help."}'`)
	_, _, err := tr.Translate(context.Background(), "T", "S")
	if err == nil || !errors.Is(err, ErrInvalidOutput) {
		t.Errorf("want ErrInvalidOutput, got %v", err)
	}
}

// TranslatorFunc は関数1つで Translator を作る。
type TranslatorFunc func(ctx context.Context, title, summary string) (string, string, error)

func (f TranslatorFunc) Translate(ctx context.Context, title, summary string) (string, string, error) {
	return f(ctx, title, summary)
}

// twoPassTestStore は 3 クラスタの未翻訳バッチを用意する。
func twoPassTestStore(t *testing.T) (*Store, []UntranslatedCluster) {
	t.Helper()
	s := openTestStore(t)
	batch := sampleBatch(1700000000)
	batch.Clusters = append(batch.Clusters,
		KagiCluster{ClusterNumber: 3, Title: "T3", ShortSummary: "S3"})
	if id, err := s.InsertBatch("world", batch, nil); err != nil || id == 0 {
		t.Fatalf("InsertBatch = %d, %v", id, err)
	}
	pending, err := s.UntranslatedClusters(1)
	if err != nil || len(pending) != 3 {
		t.Fatalf("UntranslatedClusters = %d, %v; want 3", len(pending), err)
	}
	return s, pending
}

func TestTranslateRunFallsBackAfterPrimaryPass(t *testing.T) {
	// primary が全件失敗したとき、fallback は primary の試行がすべて
	// 終わってから動くこと（FM パス中に Ollama を立ち上げない）
	s, pending := twoPassTestStore(t)
	var order []string
	primary := TranslatorFunc(func(ctx context.Context, title, summary string) (string, string, error) {
		order = append(order, "p:"+title)
		return "", "", errors.New("fm failed")
	})
	fallback := TranslatorFunc(func(ctx context.Context, title, summary string) (string, string, error) {
		order = append(order, "f:"+title)
		return "見出し", "本文", nil
	})
	run := &translateRun{store: s, primary: primary, fallback: fallback, prefix: "test"}
	translated, failures := run.run(pending)
	if translated != 3 || failures != 0 {
		t.Errorf("run = (%d, %d); want (3, 0)", translated, failures)
	}
	if run.fallbackUsed != 3 {
		t.Errorf("fallbackUsed = %d; want 3", run.fallbackUsed)
	}
	want := []string{"p:T1", "p:T2", "p:T3", "f:T1", "f:T2", "f:T3"}
	if strings.Join(order, " ") != strings.Join(want, " ") {
		t.Errorf("order = %v; want %v", order, want)
	}
	if left, err := s.UntranslatedAll(nil); err != nil || len(left) != 0 {
		t.Errorf("UntranslatedAll after run = %d, %v; want 0", len(left), err)
	}
}

func TestTranslateRunPrimarySuccessSkipsFallback(t *testing.T) {
	// primary が成功したクラスタは fallback を呼ばない
	s, pending := twoPassTestStore(t)
	primary := &countingTranslator{title: "一次"}
	fallback := &countingTranslator{err: errors.New("must not be called")}
	run := &translateRun{store: s, primary: primary, fallback: fallback, prefix: "test"}
	translated, failures := run.run(pending)
	if translated != 3 || failures != 0 {
		t.Errorf("run = (%d, %d); want (3, 0)", translated, failures)
	}
	if primary.calls != 3 || fallback.calls != 0 {
		t.Errorf("calls: primary=%d fallback=%d; want 3, 0", primary.calls, fallback.calls)
	}
}

func TestTranslateRunStopsAfterConsecutiveFallbackFailures(t *testing.T) {
	// primary も fallback も失敗するとき、fallback フェーズは連続 3 失敗で
	// 打ち切る（壊れた Ollama に時間を溶かさない）
	s, pending := twoPassTestStore(t)
	primary := &countingTranslator{err: errors.New("fm failed")}
	fallback := &countingTranslator{err: errors.New("ollama failed")}
	run := &translateRun{store: s, primary: primary, fallback: fallback, prefix: "test", maxConsec: maxConsecutiveFailures}
	translated, failures := run.run(pending)
	if translated != 0 || failures != 3 {
		t.Errorf("run = (%d, %d); want (0, 3)", translated, failures)
	}
	if primary.calls != 3 || fallback.calls != 3 {
		t.Errorf("calls: primary=%d fallback=%d; want 3, 3", primary.calls, fallback.calls)
	}
}

func TestTranslateRunLimitAppliesToBothPhases(t *testing.T) {
	// limit は primary と fallback の成功の合計に対して効く
	s, pending := twoPassTestStore(t)
	primary := &countingTranslator{err: errors.New("fm failed")}
	fallback := &countingTranslator{title: "代替"}
	run := &translateRun{store: s, primary: primary, fallback: fallback, prefix: "test", limit: 2}
	translated, failures := run.run(pending)
	if translated != 2 || failures != 0 {
		t.Errorf("run = (%d, %d); want (2, 0)", translated, failures)
	}
	if fallback.calls != 2 {
		t.Errorf("fallback calls = %d; want 2", fallback.calls)
	}
}

func TestOllamaTranslatorSuccess(t *testing.T) {
	var got ollamaChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"{\"title\":\"見出し\",\"summary\":\"本文\"}"}}`)
	}))
	defer srv.Close()

	tr := NewOllamaTranslator(srv.URL, "test-model")
	title, summary, err := tr.Translate(context.Background(), "T", "S")
	if err != nil {
		t.Fatalf("Translate: %v", err)
	}
	if title != "見出し" || summary != "本文" {
		t.Errorf("unexpected output: %q, %q", title, summary)
	}
	if got.Model != "test-model" {
		t.Errorf("model = %q; want test-model", got.Model)
	}
	if len(got.Messages) != 2 || got.Messages[0].Role != "system" {
		t.Errorf("messages = %+v", got.Messages)
	}
	if got.Options.NumPredict != ollamaNumPredict {
		t.Errorf("num_predict = %d; want %d", got.Options.NumPredict, ollamaNumPredict)
	}
	// encoding/json が RawMessage を圧縮するため、compact 同士で比較する
	var want bytes.Buffer
	if err := json.Compact(&want, []byte(fmSchema)); err != nil {
		t.Fatalf("compact schema: %v", err)
	}
	if string(got.Format) != want.String() {
		t.Errorf("format = %s; want schema", got.Format)
	}
}

func TestOllamaTranslatorNormalizesFullWidthBrackets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"{\"title\":\"見出し\",\"summary\":\"報道によると［rte.ie#1］のとおり。\"}"}}`)
	}))
	defer srv.Close()

	tr := NewOllamaTranslator(srv.URL, "test-model")
	_, summary, err := tr.Translate(context.Background(), "T", "S")
	if err != nil {
		t.Fatalf("Translate: %v", err)
	}
	if !strings.Contains(summary, "[rte.ie#1]") || strings.ContainsAny(summary, "［］") {
		t.Errorf("brackets not normalized: %q", summary)
	}
}

func TestOllamaTranslatorEmptyOutputIsNotSaved(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"{\"title\":\"見出し\",\"summary\":\"\"}"}}`)
	}))
	defer srv.Close()

	tr := NewOllamaTranslator(srv.URL, "test-model")
	_, _, err := tr.Translate(context.Background(), "T", "S")
	if err == nil || !strings.Contains(err.Error(), "empty output") {
		t.Errorf("want empty output error, got %v", err)
	}
}

func TestOllamaTranslatorEnglishEchoIsRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"{\"title\":\"Samsung unveils 200MP sensor\",\"summary\":\"The company announced the sensor.\"}"}}`)
	}))
	defer srv.Close()

	tr := NewOllamaTranslator(srv.URL, "test-model")
	_, _, err := tr.Translate(context.Background(), "T", "S")
	if err == nil || !errors.Is(err, ErrInvalidOutput) {
		t.Errorf("want ErrInvalidOutput, got %v", err)
	}
}

func TestOllamaTranslatorDoesNotRetryServerError(t *testing.T) {
	// モデル ロード中の 503 でも再試行しない。失敗は次回の掃除ループに委ねる
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		http.Error(w, "loading model", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	tr := NewOllamaTranslator(srv.URL, "test-model")
	_, _, err := tr.Translate(context.Background(), "T", "S")
	if err == nil || !strings.Contains(err.Error(), "http 503") {
		t.Fatalf("want http 503 error, got %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("request count = %d; want 1 (no retry)", got)
	}
}

func TestOllamaTranslatorHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	tr := NewOllamaTranslator(srv.URL, "test-model")
	_, _, err := tr.Translate(context.Background(), "T", "S")
	if err == nil || !strings.Contains(err.Error(), "http 500") {
		t.Errorf("want http 500 error, got %v", err)
	}
}

func TestOllamaTranslatorUnload(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/generate" {
			t.Errorf("path = %q; want /api/generate", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	tr := NewOllamaTranslator(srv.URL, "test-model")
	if err := tr.Unload(context.Background()); err != nil {
		t.Fatalf("Unload: %v", err)
	}
	if got["model"] != "test-model" {
		t.Errorf("model = %v; want test-model", got["model"])
	}
	// keep_alive: 0 で即時アンロードを指示する
	ka, ok := got["keep_alive"].(float64)
	if !ok || ka != 0 {
		t.Errorf("keep_alive = %v; want 0", got["keep_alive"])
	}
}
