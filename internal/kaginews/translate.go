package kaginews

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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

// ErrRefused indicates a permanent refusal by the primary model (e.g. the
// on-device Apple Foundation Model declining sensitive news content).
// Retrying cannot succeed, so the two-pass runner hands the cluster to the
// fallback translator instead.
var ErrRefused = errors.New("model refused to answer")

// ErrTimeout marks an attempt that hit its time limit. Some content makes
// the FM time out repeatedly, so the two-pass runner hands such clusters to
// the fallback translator.
var ErrTimeout = errors.New("model timed out")

// ErrInvalidOutput marks a "successful" model response that is not a usable
// translation: an empty title or summary, or text without any Japanese
// character (the model echoed the English input). The same model tends to
// repeat this, so it is not retried and the chain switches to the fallback.
var ErrInvalidOutput = errors.New("invalid translation output")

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
// There is no retry: a local model either translates or it does not, and
// failed clusters are simply picked up again by the next sweep.
func (t *FMTranslator) Translate(ctx context.Context, title, summary string) (string, string, error) {
	prompt := "TITLE: " + title + "\n\nSUMMARY:\n" + summary
	return t.tryOnce(ctx, prompt)
}

// fmAttemptTimeout は 1 回の試行の上限。テストが短縮できるよう変数にしている。
// 正常な翻訳は 15 秒程度で終わるため 45 秒あれば十分な余地があり、ハングし
// たときの待ち時間を短くする。フォールバックがある設定では、タイムアウトし
// たクラスタは同じ実行内のフェーズ 2 で Ollama が拾う
var fmAttemptTimeout = 45 * time.Second

func (t *FMTranslator) tryOnce(ctx context.Context, prompt string) (string, string, error) {
	// 正常な翻訳は 15 秒程度で終わる。ハングした場合は fmAttemptTimeout
	// （既定 45 秒）で打ち切る。失敗クラスタはリトライせず、次回の掃除
	// ループ（1 時間ごと）に委ねる
	cctx, cancel := context.WithTimeout(ctx, fmAttemptTimeout)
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
			if ctx.Err() != nil {
				return "", "", fmt.Errorf("fm respond: canceled: %w", ctx.Err())
			}
			// 90 秒の試行単位タイムアウト。恒久化することがあるため
			// マークしてチェーンのフォールバック判定に使う
			return "", "", fmt.Errorf("fm respond: %w", ErrTimeout)
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			// Apple FM のガードレールによる恒久拒否は ErrRefused として
			// マークする（チェーンのフォールバック判定に使う）
			if strings.Contains(msg, "refused to answer") {
				return "", "", fmt.Errorf("fm respond: %w: %s", ErrRefused, msg)
			}
			return "", "", fmt.Errorf("fm respond: %w: %s", err, msg)
		}
		return "", "", fmt.Errorf("fm respond: %w", err)
	}
	var parsed fmOutput
	if err := json.Unmarshal(out, &parsed); err != nil {
		return "", "", fmt.Errorf("fm respond: parse output: %w (%.200s)", err, out)
	}
	if err := validateTranslation(parsed); err != nil {
		return "", "", fmt.Errorf("fm respond: %w", err)
	}
	return parsed.Title, parsed.Summary, nil
}

// OllamaTranslator calls a local LLM served by Ollama (/api/chat) and is used
// as the fallback translator when the primary model refuses content. The
// model is loaded on demand by Ollama and unloaded after its idle timeout,
// so no memory is held while translation is not running.
type OllamaTranslator struct {
	url    string // e.g. http://127.0.0.1:11434
	model  string // e.g. qwen3:4b-instruct
	client *http.Client
}

// Unloader is implemented by translators that hold resources (a loaded local
// model) and can release them on request.
type Unloader interface {
	Unload(ctx context.Context) error
}

// NewOllamaTranslator returns a ready translator for the given Ollama server.
func NewOllamaTranslator(url, model string) *OllamaTranslator {
	return &OllamaTranslator{
		url:    strings.TrimSuffix(url, "/"),
		model:  model,
		client: &http.Client{Timeout: 90 * time.Second},
	}
}

type ollamaChatRequest struct {
	Model    string          `json:"model"`
	Messages []ollamaMessage `json:"messages"`
	Stream   bool            `json:"stream"`
	Format   json.RawMessage `json:"format"`
	Options  ollamaOptions   `json:"options"`
}

type ollamaMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ollamaOptions struct {
	Temperature float64 `json:"temperature"`
	// NumPredict は生成トークン数の上限。モデルの暴走生成が CPU を食い
	// 潰すのを防ぐ安全弁であり、通常の翻訳は必要な分だけ生成して自然に
	// 停止する。長文の要約（3 段落＋出典マーカー多数）でも JSON が
	// 完走するよう 1024 にしている
	NumPredict int `json:"num_predict,omitempty"`
}

// ollamaNumPredict は 1 リクエストの生成トークン上限。短い要約は 600
// トークン前後で完走するが、3 段落の長文要約は 512 では打ち切られて
// JSON が壊れるため 1024 にしている
const ollamaNumPredict = 1024

type ollamaChatResponse struct {
	Message ollamaMessage `json:"message"`
}

// Translate posts one chat request. There is no retry: a local model either
// translates or it does not, and failed clusters are picked up again by the
// next sweep.
func (t *OllamaTranslator) Translate(ctx context.Context, title, summary string) (string, string, error) {
	body := ollamaChatRequest{
		Model: t.model,
		Messages: []ollamaMessage{
			{Role: "system", Content: translateInstructions},
			{Role: "user", Content: "TITLE: " + title + "\n\nSUMMARY:\n" + summary},
		},
		Stream:  false,
		Format:  json.RawMessage(fmSchema),
		Options: ollamaOptions{Temperature: 0.2, NumPredict: ollamaNumPredict},
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return "", "", fmt.Errorf("ollama chat: %w", err)
	}
	return t.tryOnce(ctx, payload)
}

func (t *OllamaTranslator) tryOnce(ctx context.Context, payload []byte) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url+"/api/chat", bytes.NewReader(payload))
	if err != nil {
		return "", "", fmt.Errorf("ollama chat: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("ollama chat: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return "", "", fmt.Errorf("ollama chat: http %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var chat ollamaChatResponse
	if err := json.NewDecoder(resp.Body).Decode(&chat); err != nil {
		return "", "", fmt.Errorf("ollama chat: decode response: %w", err)
	}
	var parsed fmOutput
	if err := json.Unmarshal([]byte(chat.Message.Content), &parsed); err != nil {
		return "", "", fmt.Errorf("ollama chat: parse output: %w (%.200s)", err, chat.Message.Content)
	}
	// 一部のモデルは出典マーカーの半角括弧を全角化してしまう。UI 側は
	// マーカーをそのまま表示するため、半角へ戻して FM の出力と揃える
	title := normalizeBrackets(parsed.Title)
	summary := normalizeBrackets(parsed.Summary)
	if err := validateTranslation(fmOutput{Title: title, Summary: summary}); err != nil {
		return "", "", fmt.Errorf("ollama chat: %w", err)
	}
	return title, summary, nil
}

// Unload asks Ollama to evict the model from memory immediately. Ollama
// would otherwise keep the model resident for its idle timeout (5 minutes by
// default) after the last request, which wastes memory for most of the day
// when translation runs only a few times per day.
func (t *OllamaTranslator) Unload(ctx context.Context) error {
	body, err := json.Marshal(map[string]any{"model": t.model, "keep_alive": 0})
	if err != nil {
		return fmt.Errorf("ollama unload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url+"/api/generate", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("ollama unload: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		return fmt.Errorf("ollama unload: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ollama unload: http %d", resp.StatusCode)
	}
	return nil
}

// validateTranslation treats an empty or non-Japanese output as a failed
// translation (ErrInvalidOutput). Saving it would leave a cluster that is
// marked translated yet still shows English or blank, and the untranslated
// queries would never pick it up again.
func validateTranslation(o fmOutput) error {
	if strings.TrimSpace(o.Title) == "" || strings.TrimSpace(o.Summary) == "" {
		return fmt.Errorf("%w: empty output (title %d chars, summary %d chars)", ErrInvalidOutput, len(o.Title), len(o.Summary))
	}
	if !containsJapanese(o.Title) || !containsJapanese(o.Summary) {
		return fmt.Errorf("%w: no Japanese character in title or summary", ErrInvalidOutput)
	}
	return nil
}

// containsJapanese reports whether s has any kana or kanji character.
func containsJapanese(s string) bool {
	for _, r := range s {
		if (r >= 0x3040 && r <= 0x30FF) || // hiragana + katakana
			(r >= 0x3400 && r <= 0x9FFF) || // CJK extension A + unified ideographs
			(r >= 0xF900 && r <= 0xFAFF) { // CJK compatibility ideographs
			return true
		}
	}
	return false
}

// normalizeBrackets maps full-width brackets used by some CJK models back to
// ASCII so that source markers like [rte.ie#1] keep one uniform style.
func normalizeBrackets(s string) string {
	return strings.NewReplacer("［", "[", "］", "]").Replace(s)
}

// TranslatorPair holds the two translators of a refresh run: the on-device
// Apple FM as primary, plus an optional fallback translator (the configured
// Ollama model) for clusters the primary failed on. The fallback runs as a
// second pass, only after the primary pass has gone through every cluster,
// so the two models never compete for CPU and memory.
type TranslatorPair struct {
	Primary  Translator
	Fallback Translator // nil disables the second pass
}

// NewTranslatorForConfig builds the translator pair used by refresh and
// backfill: the on-device Apple FM as primary, plus the configured Ollama
// model as a fallback for clusters the FM failed on. An empty ollama_model
// keeps the FM-only behavior.
func NewTranslatorForConfig(cfg *Config) (*TranslatorPair, error) {
	primary, err := NewFMTranslator()
	if err != nil {
		return nil, err
	}
	if cfg.OllamaModel == "" {
		return &TranslatorPair{Primary: primary}, nil
	}
	return &TranslatorPair{
		Primary:  primary,
		Fallback: NewOllamaTranslator(cfg.OllamaURL, cfg.OllamaModel),
	}, nil
}
