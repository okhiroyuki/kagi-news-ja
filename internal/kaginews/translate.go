package kaginews

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Translator turns an English title+summary into Japanese.
type Translator interface {
	Translate(ctx context.Context, title, summary string) (titleJa, summaryJa string, err error)
}

const translateInstructions = `あなたはプロの英日翻訳者です。入力は英語のニュース見出し(TITLE)と要約(SUMMARY)です。
- TITLE と SUMMARY を自然で読みやすい日本語に翻訳する。
- 固有名詞は一般に定着した日本語表記があればそれを使う。
- 段落構成は原文どおりに保つ。
- 出典マーカー（[domain#n] 形式）は原文の位置どおりに保持する。マーカーの追加・削除・言い換えをしてはならない。
- ラベル(TITLE: / SUMMARY:)や出典マーカーは翻訳・言い換えしない。
- summary フィールドには見出しの言い換えや繰り返しを含めてはならない。要約の本文だけを書く。
- 日本語以外の文字（簡体字・異体字・ハングル等）を混ぜてはならない。
- 日付や数値は原文の意味どおりに日本語として自然に書く（例: 12月27日）。
- 翻訳以外の説明・注釈・挨拶は一切書かない。`

// fmSchema is the structured-output schema for fm respond.
const fmSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["title", "summary"],
  "properties": {
    "title":   { "type": "string" },
    "summary": { "type": "string" }
  }
}`

// FMTranslator calls the on-device Apple Foundation Model through the official
// `fm` CLI (macOS 26+). It is the default Translator implementation.
type FMTranslator struct {
	schemaPath string
	// fmCommand は実行する CLI の名前。テストが偽コマンドを注入して
	// fm CLI なしでリトライ・パースの振る舞いを検証できるようにしている
	fmCommand string
}

// NewFMTranslator writes the output schema to a temp file and returns a ready
// translator.
func NewFMTranslator() (*FMTranslator, error) {
	dir, err := os.MkdirTemp("", "kagi-news-schema")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "translation-schema.json")
	if err := os.WriteFile(path, []byte(fmSchema), 0o600); err != nil {
		return nil, err
	}
	return &FMTranslator{schemaPath: path, fmCommand: "fm"}, nil
}

type fmOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

// Translate runs one `fm respond` invocation. The on-device model is slow
// (~10s per cluster), so callers should run translations sequentially.
// Transient failures (model eviction, memory pressure) are retried up to
// 3 times with a short backoff.
func (t *FMTranslator) Translate(ctx context.Context, title, summary string) (string, string, error) {
	prompt := "TITLE: " + title + "\n\nSUMMARY:\n" + summary
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return "", "", fmt.Errorf("fm respond: canceled: %w", ctx.Err())
			case <-time.After(backoff(attempt)):
			}
		}
		titleJa, summaryJa, err := t.tryOnce(ctx, prompt)
		if err == nil {
			return titleJa, summaryJa, nil
		}
		if ctx.Err() != nil {
			return "", "", err
		}
		lastErr = err
	}
	return "", "", lastErr
}

// backoff はリトライ間隔。テストが待ち時間をゼロ近くに短縮できるよう変数にしている
var backoff = func(attempt int) time.Duration {
	if attempt <= 2 {
		return 2 * time.Second
	}
	return 5 * time.Second
}

func (t *FMTranslator) tryOnce(ctx context.Context, prompt string) (string, string, error) {
	// 正常な翻訳は 15 秒程度で終わる。ハングした場合は 90 秒で打ち切って
	// リトライに進む（3 分だと 1 クラスタの失敗で 9 分を消す）
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	var stderr strings.Builder
	cmd := exec.CommandContext(cctx, t.fmCommand, "respond",
		"--no-stream",
		"--schema", t.schemaPath,
		"--guardrails", "permissive-content-transformations",
		"-i", translateInstructions,
	)
	cmd.Stdin = strings.NewReader(prompt)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if cctx.Err() != nil {
			return "", "", fmt.Errorf("fm respond: timed out or canceled")
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", "", fmt.Errorf("fm respond: %w: %s", err, msg)
		}
		return "", "", fmt.Errorf("fm respond: %w", err)
	}
	var parsed fmOutput
	if err := json.Unmarshal(out, &parsed); err != nil {
		return "", "", fmt.Errorf("fm respond: parse output: %w (%.200s)", err, out)
	}
	return parsed.Title, parsed.Summary, nil
}
