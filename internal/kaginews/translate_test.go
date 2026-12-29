package kaginews

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func TestFMTranslatorContextCanceled(t *testing.T) {
	tr := newTestTranslator(t, `sleep 5`)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, _, err := tr.Translate(ctx, "T", "S")
	if err == nil {
		t.Fatal("want error when the context is canceled")
	}
}
