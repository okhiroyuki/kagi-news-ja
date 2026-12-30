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

// fastBackoff shrinks the retry backoff so that retry tests finish quickly.
func fastBackoff(t *testing.T) {
	t.Helper()
	old := backoff
	backoff = func(int) time.Duration { return time.Millisecond }
	t.Cleanup(func() { backoff = old })
}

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
	fastBackoff(t)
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

func TestFMTranslatorRetriesTransientFailure(t *testing.T) {
	// 1 回目は失敗し、2 回目で成功する。リトライで回復することを確かめる
	counter := filepath.Join(t.TempDir(), "count")
	script := fmt.Sprintf(`
C=$(cat %q 2>/dev/null || echo 0)
C=$((C+1))
echo "$C" > %q
if [ "$C" -lt 2 ]; then
  echo "simulated transient failure" >&2
  exit 1
fi
%s
`, counter, counter, fakeFmOutput)
	tr := newTestTranslator(t, script)
	title, summary, err := tr.Translate(context.Background(), "T", "S")
	if err != nil {
		t.Fatalf("Translate should recover on retry: %v", err)
	}
	if title != "タイトル" || summary != "要約" {
		t.Errorf("unexpected output: %q, %q", title, summary)
	}
}

func TestFMTranslatorGivesUpAfterThreeAttempts(t *testing.T) {
	tr := newTestTranslator(t, `echo "always failing" >&2; exit 7`)
	_, _, err := tr.Translate(context.Background(), "T", "S")
	if err == nil || !strings.Contains(err.Error(), "fm respond") {
		t.Errorf("want fm respond error, got %v", err)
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
	// 試行単位のタイムアウトは 3 回リトライしたうえで ErrTimeout が付く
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
// which translator a ChainTranslator routes to.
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

func TestChainTranslatorFallsBackOnInvalidOutput(t *testing.T) {
	primary := &echoTranslator{err: ErrInvalidOutput}
	fallbackCalled := false
	fallback := TranslatorFunc(func(ctx context.Context, title, summary string) (string, string, error) {
		fallbackCalled = true
		return "日本語タイトル", "日本語要約", nil
	})
	chain := NewChainTranslator(primary, fallback)
	title, summary, err := chain.Translate(context.Background(), "T", "S")
	if err != nil {
		t.Fatalf("Translate: %v", err)
	}
	if !fallbackCalled || title != "日本語タイトル" || summary != "日本語要約" {
		t.Errorf("fallback not used: called=%v, title=%q, summary=%q", fallbackCalled, title, summary)
	}
}

// echoTranslator は指定されたエラーをそのまま返す。
type echoTranslator struct{ err error }

func (e *echoTranslator) Translate(ctx context.Context, title, summary string) (string, string, error) {
	return "", "", e.err
}

// TranslatorFunc は関数1つで Translator を作る。
type TranslatorFunc func(ctx context.Context, title, summary string) (string, string, error)

func (f TranslatorFunc) Translate(ctx context.Context, title, summary string) (string, string, error) {
	return f(ctx, title, summary)
}

func TestChainTranslatorFallsBackOnlyOnRefusal(t *testing.T) {
	fm := &countingTranslator{err: fmt.Errorf("fm respond: %w: refused", ErrRefused)}
	ollama := &countingTranslator{title: "代替"}
	chain := NewChainTranslator(fm, ollama)
	title, _, err := chain.Translate(context.Background(), "T", "S")
	if err != nil {
		t.Fatalf("Translate: %v", err)
	}
	if fm.calls != 1 || ollama.calls != 1 {
		t.Errorf("calls: fm=%d ollama=%d; want 1, 1", fm.calls, ollama.calls)
	}
	if title != "代替" {
		t.Errorf("title = %q; want 代替", title)
	}

	// 拒否以外の一次エラーはフォールバックに回さずそのまま返る
	fm = &countingTranslator{err: fmt.Errorf("fm respond: exit status 7")}
	ollama = &countingTranslator{title: "代替"}
	chain = NewChainTranslator(fm, ollama)
	_, _, err = chain.Translate(context.Background(), "T", "S")
	if err == nil || ollama.calls != 0 {
		t.Errorf("non-fallback error should not fall back: err=%v ollama=%d", err, ollama.calls)
	}

	// タイムアウトはフォールバック対象
	fm = &countingTranslator{err: fmt.Errorf("fm respond: %w", ErrTimeout)}
	ollama = &countingTranslator{title: "代替"}
	chain = NewChainTranslator(fm, ollama)
	_, _, err = chain.Translate(context.Background(), "T", "S")
	if err != nil || ollama.calls != 1 {
		t.Errorf("timeout should fall back: err=%v ollama=%d", err, ollama.calls)
	}

	// 一次成功時はフォールバックを呼ばない
	fm = &countingTranslator{title: "一次"}
	ollama = &countingTranslator{title: "代替"}
	chain = NewChainTranslator(fm, ollama)
	title, _, _ = chain.Translate(context.Background(), "T", "S")
	if title != "一次" || ollama.calls != 0 {
		t.Errorf("primary success should not touch fallback: title=%q ollama=%d", title, ollama.calls)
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

func TestOllamaTranslatorRetriesServerError(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) < 2 {
			http.Error(w, "loading model", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"{\"title\":\"見出し\",\"summary\":\"本文\"}"}}`)
	}))
	defer srv.Close()

	tr := NewOllamaTranslator(srv.URL, "test-model")
	title, _, err := tr.Translate(context.Background(), "T", "S")
	if err != nil {
		t.Fatalf("Translate should recover on retry: %v", err)
	}
	if title != "見出し" {
		t.Errorf("title = %q", title)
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
