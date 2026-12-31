package kaginews

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// server serves the PWA and its JSON API.
type server struct {
	cfg        *Config
	store      *Store
	trans      *TranslatorPair
	refreshMu  sync.Mutex
	refreshing bool
	lastResult string
}

func NewServer(cfg *Config, store *Store) *server {
	pair, err := NewTranslatorForConfig(cfg)
	if err != nil {
		log.Fatalf("translator: %v", err)
	}
	return &server{cfg: cfg, store: store, trans: pair}
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// tailscale serve --set-path=/news のようなパス prefix 配下でも動くよう、
	// ここで prefix を剥がしてからルーティングする
	if base := strings.TrimSuffix(s.cfg.BasePath, "/"); base != "" {
		if r.URL.Path == base {
			http.Redirect(w, r, base+"/", http.StatusMovedPermanently)
			return
		}
		if !strings.HasPrefix(r.URL.Path, base+"/") {
			http.NotFound(w, r)
			return
		}
		r2 := r.Clone(r.Context())
		u := *r.URL
		u.Path = strings.TrimPrefix(r.URL.Path, base)
		r2.URL = &u
		r = r2
	}
	switch {
	case r.URL.Path == "/api/categories":
		s.handleCategories(w, r)
	case len(r.URL.Path) > len("/api/batch/") && r.URL.Path[:len("/api/batch/")] == "/api/batch/":
		s.handleBatch(w, r, r.URL.Path[len("/api/batch/"):])
	case r.URL.Path == "/api/refresh" && r.Method == http.MethodPost:
		s.handleRefresh(w, r)
	case r.URL.Path == "/api/status":
		s.handleStatus(w, r)
	case r.URL.Path == "/api/chaos":
		s.handleChaos(w, r)
	case r.URL.Path == "/api/read" && r.Method == http.MethodGet:
		s.handleReadGet(w, r)
	case r.URL.Path == "/api/read" && r.Method == http.MethodPut:
		s.handleReadPut(w, r)
	default:
		handleStatic(w, r)
	}
}

type categoryStatus struct {
	Name      string `json:"name"`
	File      string `json:"file"`
	Translate bool   `json:"translate"`
	BatchTs   int64  `json:"batch_ts"`
	Pending   int    `json:"pending"`
}

func (s *server) handleCategories(w http.ResponseWriter, r *http.Request) {
	out := make([]categoryStatus, 0, len(s.cfg.Categories))
	for _, c := range s.cfg.Categories {
		ts, _ := s.store.LatestBatchTimestamp(c.File)
		pending, _ := s.store.PendingCount(c.File)
		out = append(out, categoryStatus{Name: c.Name, File: c.File, Translate: c.Translate, BatchTs: ts, Pending: pending})
	}
	writeJSON(w, out)
}

func (s *server) handleBatch(w http.ResponseWriter, r *http.Request, file string) {
	for _, c := range s.cfg.Categories {
		if c.File == file {
			clusters, _, err := s.store.LatestClusters(file)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if clusters == nil {
				clusters = []ClusterView{}
			}
			writeJSON(w, clusters)
			return
		}
	}
	http.Error(w, "unknown category", http.StatusNotFound)
}

// handleRefresh starts a background refresh (fetch + translate). Only one can
// run at a time; the result is observable via /api/status.
func (s *server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	if !s.tryStartRefresh() {
		writeJSON(w, map[string]string{"state": "already_running"})
		return
	}
	writeJSON(w, map[string]string{"state": "started"})
}

// tryStartRefresh starts a refresh if none is running, and reports whether it
// started. Used by both the /api/refresh endpoint and the scheduler.
func (s *server) tryStartRefresh() bool {
	if !s.refreshMu.TryLock() {
		return false
	}
	s.refreshMu.Unlock()
	if s.refreshing {
		return false
	}
	s.refreshing = true
	go func() {
		defer func() {
			s.refreshMu.Lock()
			s.refreshing = false
			s.refreshMu.Unlock()
		}()
		s.lastResult = RunRefresh(s.cfg, s.store)
	}()
	return true
}

// translateSweepInterval は翻訳専用掃除ループの間隔。新しいバッチは
// 1 日 1 回届くが、翻訳の再試行も 1 日 1 回だと失敗が丸 1 日放置される
// ため、fetch なしで未翻訳を拾う
const translateSweepInterval = time.Hour

// StartTranslateSweeper runs the hourly translate-only sweep inside the
// resident server. KAGI_NEWS_NO_REFRESH が設定されているときは起動しない
// （スモーク確認やCIで、ネットワーク・モデルなしの起動だけを検証するため）。
func (s *server) StartTranslateSweeper() {
	if os.Getenv("KAGI_NEWS_NO_REFRESH") != "" {
		return
	}
	go func() {
		t := time.NewTicker(translateSweepInterval)
		defer t.Stop()
		for range t.C {
			s.tryStartSweep()
		}
	}()
}

// tryStartSweep starts the translate-only sweep if no refresh or sweep is
// running. A refresh in progress takes precedence; the skipped sweep is
// picked up by the next hourly tick.
func (s *server) tryStartSweep() bool {
	if !s.refreshMu.TryLock() {
		return false
	}
	s.refreshMu.Unlock()
	if s.refreshing {
		return false
	}
	s.refreshing = true
	go func() {
		defer func() {
			s.refreshMu.Lock()
			s.refreshing = false
			s.refreshMu.Unlock()
		}()
		if out := RunTranslateOnly(s.cfg, s.store, s.trans); out != "" {
			log.Print(out)
		}
	}()
	return true
}

// StartRefreshScheduler runs the daily refresh inside the resident server,
// replacing the former dedicated launchd agent. It runs once on startup as
// catch-up (idempotent, same as the old agent's RunAtLoad), then at every
// clock time in config's refresh_times (default 00:30 only, matching the
// Kagi News update cadence around noon UTC; shasetsu.jp adds an evening run
// because its day pages fill up gradually during the day).
// KAGI_NEWS_NO_REFRESH が設定されているときは両方ともスキップする。スモーク
// 確認（scripts/smoke.sh）やCIで、ネットワークなしに起動だけを検証するため。
func (s *server) StartRefreshScheduler() {
	if os.Getenv("KAGI_NEWS_NO_REFRESH") != "" {
		log.Printf("KAGI_NEWS_NO_REFRESH is set; skipping startup and scheduled refresh")
		return
	}
	go func() {
		s.tryStartRefresh()
		for {
			now := time.Now()
			next := nextRun(now, s.cfg.RefreshTimes)
			time.Sleep(time.Until(next))
			// A tick missed while the Mac was asleep fires late on wake; a
			// manual refresh in progress is skipped and retried next day, or
			// can be run via /api/refresh.
			s.tryStartRefresh()
		}
	}()
}

// nextRun returns the soonest occurrence of any configured HH:MM time after
// now, in local time.
func nextRun(now time.Time, times []string) time.Time {
	var best time.Time
	for _, t := range times {
		h, m, _ := strings.Cut(t, ":")
		hour, _ := strconv.Atoi(h)
		minute, _ := strconv.Atoi(m)
		cand := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
		if !cand.After(now) {
			cand = cand.AddDate(0, 0, 1)
		}
		if best.IsZero() || cand.Before(best) {
			best = cand
		}
	}
	return best
}

func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	state := "idle"
	if s.refreshing {
		state = "running"
	}
	writeJSON(w, map[string]string{"state": state, "last_result": s.lastResult})
}

// handleChaos serves the stored World Tension Index. Nothing stored is a
// JSON null so the UI can simply hide the indicator.
func (s *server) handleChaos(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.LatestChaos()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, v)
}

// categoryFileExists reports whether file is one of the configured category
// files. read_state is keyed by category file, so unknown files must be
// rejected to keep the table closed to the config.
func (s *server) categoryFileExists(file string) bool {
	for _, c := range s.cfg.Categories {
		if c.File == file {
			return true
		}
	}
	return false
}

func (s *server) handleReadGet(w http.ResponseWriter, r *http.Request) {
	file := r.URL.Query().Get("category")
	if !s.categoryFileExists(file) {
		http.Error(w, "unknown category", http.StatusNotFound)
		return
	}
	st, err := s.store.GetReadState(file)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, st)
}

// handleReadPut accepts {category, batch_ts, read} and merges it into the
// stored state. The merged state is returned so the client can adopt it.
func (s *server) handleReadPut(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Category string `json:"category"`
		BatchTs  int64  `json:"batch_ts"`
		Read     []int  `json:"read"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := json.Unmarshal(body, &in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !s.categoryFileExists(in.Category) {
		http.Error(w, "unknown category", http.StatusNotFound)
		return
	}
	st, err := s.store.MergeReadState(in.Category, in.BatchTs, in.Read)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, st)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// RunRefresh fetches every configured category and translates what is new.
// It is used by the server's /api/refresh endpoint and by `server -refresh`
// (the launchd one-shot mode).
//
// Translation is not tied to new batches: when a batch is unchanged, any
// clusters the translator failed on earlier are retried, so one bad run does
// not leave holes in the news. A failed cluster is never retried inside one
// run; it waits for the next run instead.
func RunRefresh(cfg *Config, store *Store) string {
	release, err := refreshLock(cfg)
	if err != nil {
		return "another refresh is already running"
	}
	defer release()
	trans, err := NewTranslatorForConfig(cfg)
	if err != nil {
		return fmt.Sprintf("translator init: %v", err)
	}
	start := time.Now()
	var report []string
	for _, cat := range cfg.Categories {
		batch, raws, err := fetchCategory(cat)
		if err != nil {
			report = append(report, fmt.Sprintf("%s: fetch error: %v", cat.Name, err))
			continue
		}
		prevTs, _ := store.LatestBatchTimestamp(cat.File)
		batchID, err := store.LatestBatchID(cat.File)
		if err != nil {
			report = append(report, fmt.Sprintf("%s: db error: %v", cat.Name, err))
			continue
		}
		if prevTs == batch.Timestamp {
			report = append(report, fmt.Sprintf("%s: unchanged (ts=%d)", cat.Name, batch.Timestamp))
		} else {
			inserted, err := store.InsertBatch(cat.File, batch, raws)
			if err != nil {
				report = append(report, fmt.Sprintf("%s: store error: %v", cat.Name, err))
				continue
			}
			if inserted == 0 { // already stored by a concurrent run
				batchID, _ = store.LatestBatchID(cat.File)
				report = append(report, fmt.Sprintf("%s: unchanged (ts=%d)", cat.Name, batch.Timestamp))
			} else {
				batchID = inserted
				if !cat.Translate {
					report = append(report, fmt.Sprintf("%s: new batch (%d clusters, no translation)", cat.Name, len(batch.Clusters)))
					continue
				}
			}
		}
		if !cat.Translate || batchID == 0 {
			continue
		}
		n, fails, viaFb := translatePending(store, trans, batchID)
		report = append(report, fmt.Sprintf("%s: %s", cat.Name, translateReportLine(n, viaFb, fails)))
	}
	// 旧バッチに残った未翻訳は最新バッチの処理対象外なので、ここで
	// 巻き取る。新バッチの到着で「次の実行で再試行」が失われるのを防ぐ
	exclude := untranslatedExclude(cfg)
	caught, caughtFails, caughtViaFb := translateCatchUp(store, trans, exclude, catchUpLimit)
	if caught > 0 || caughtFails > 0 {
		report = append(report, fmt.Sprintf("leftovers: %s", translateReportLine(caught, caughtViaFb, caughtFails)))
	}
	// 緊張指数はバッチと同じ日次サイクルで届く。取得して保存し、
	// 説明文の未翻訳があれば翻訳する
	chaos, err := FetchChaos()
	if err != nil {
		report = append(report, fmt.Sprintf("chaos: fetch error: %v", err))
	} else {
		saved, err := store.SaveChaos(chaos)
		if err != nil {
			report = append(report, fmt.Sprintf("chaos: store error: %v", err))
		} else if saved {
			report = append(report, fmt.Sprintf("chaos: new index (score=%d)", chaos.Score))
		}
		if line := translateChaos(store, trans); line != "" {
			report = append(report, line)
		}
	}
	out := fmt.Sprintf("refresh done in %s: %s", time.Since(start).Round(time.Second), join(report, "; "))
	log.Print(out)
	return out
}

// fetchCategory downloads one category's batch from its configured source.
// Kagi News categories read the public JSON; categories with a "source" fetch
// the batch locally (currently only shasetsu.jp).
func fetchCategory(cat Category) (*KagiBatch, []string, error) {
	switch cat.Source {
	case "":
		return FetchBatch(cat.File)
	case "shasetsu":
		return FetchShasetsu(time.Now())
	default:
		return nil, nil, fmt.Errorf("unknown source %q", cat.Source)
	}
}

// untranslatedExclude lists the category files excluded from translation
// (e.g. categories written in Japanese and never translated).
func untranslatedExclude(cfg *Config) []string {
	var exclude []string
	for _, cat := range cfg.Categories {
		if !cat.Translate {
			exclude = append(exclude, cat.File)
		}
	}
	return exclude
}

// catchUpLimit bounds how many leftover untranslated clusters from older
// batches one refresh run picks up, so a large backlog cannot stretch the
// daily run indefinitely. The rest stays for the next run.
const catchUpLimit = 20

// maxConsecutiveFailures は最終失敗が連続したときの打ち切り回数。壊れた
// モデル状態（CLI がない、Ollama が落ちている等）に 1 実行の時間を溶かさ
// ないための保険である
const maxConsecutiveFailures = 3

// translateRun は 2 フェーズで翻訳する。
//
// フェーズ 1 で primary が全クラスタを 1 回ずつ試し、失敗したものは退避す
// る。primary の試行がすべて終わってから、フェーズ 2 で fallback が退避分
// を 1 回ずつ試す。どちらの翻訳器もリトライしない。ローカル LLM は再試行
// で結果が変わることがほとんどなく、失敗は次回の実行（1 時間ごとの掃除ル
// ープや翌日の refresh）に委ねるほうが CPU とメモリの節約になる。
//
// fallback がない設定ではフェーズ 1 の失敗がそのまま確定失敗になり、
// maxConsec 連続した時点で打ち切る。fallback がある設定ではフェーズ 1 は
// 打ち切りなしで全件回し（FM の失敗は Ollama が拾う）、フェーズ 2 の連続
// 失敗で打ち切る。
type translateRun struct {
	store     *Store
	primary   Translator
	fallback  Translator
	prefix    string // ログ接頭辞（"translate", "catch-up", "backfill"）
	limit     int    // 翻訳成功数の上限。0 は無制限
	maxConsec int    // 連続失敗による打ち切り。0 は無制限
	// fallbackUsed はフェーズ 2 で翻訳できた件数。レポート表示に使う
	fallbackUsed int
}

func (r *translateRun) run(pending []UntranslatedCluster) (translated, failures int) {
	if len(pending) == 0 {
		return 0, 0
	}
	// フェーズ 1: primary
	var deferred []UntranslatedCluster
	consecutive := 0
	for _, c := range pending {
		if r.limitReached(translated) {
			return translated, failures
		}
		titleJa, summaryJa, err := r.primary.Translate(context.Background(), c.Title, c.Summary)
		if err == nil {
			consecutive = 0
			if r.save(c, titleJa, summaryJa) {
				translated++
			} else {
				failures++
			}
			continue
		}
		log.Printf("%s (cluster %s): %v", r.prefix, truncate(c.Title, 40), err)
		if r.fallback != nil {
			// 失敗の確定はフェーズ 2 まで待つ
			deferred = append(deferred, c)
			continue
		}
		failures++
		consecutive++
		r.markFailed(c)
		if r.maxConsec > 0 && consecutive >= r.maxConsec {
			log.Printf("%d consecutive failures, stopping %s", r.maxConsec, r.prefix)
			return translated, failures
		}
	}
	if r.fallback == nil {
		return translated, failures
	}
	// フェーズ 2: fallback。ここで初めて Ollama のモデルがロードされ、
	// FM パス中に CPU・メモリを取り合わない。パスが終わったらモデルを
	// メモリから即時解放する（放置するとアイドルタイムアウトまで居座る）
	defer func() {
		if u, ok := r.fallback.(Unloader); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := u.Unload(ctx); err != nil {
				log.Printf("fallback unload: %v", err)
			}
		}
	}()
	consecutive = 0
	for _, c := range deferred {
		if r.limitReached(translated) {
			return translated, failures
		}
		titleJa, summaryJa, err := r.fallback.Translate(context.Background(), c.Title, c.Summary)
		if err == nil {
			consecutive = 0
			if r.save(c, titleJa, summaryJa) {
				translated++
				r.fallbackUsed++
			} else {
				failures++
			}
			continue
		}
		log.Printf("%s fallback (cluster %s): %v", r.prefix, truncate(c.Title, 40), err)
		failures++
		consecutive++
		r.markFailed(c)
		if r.maxConsec > 0 && consecutive >= r.maxConsec {
			log.Printf("%d consecutive fallback failures, stopping %s", r.maxConsec, r.prefix)
			return translated, failures
		}
	}
	return translated, failures
}

func (r *translateRun) limitReached(translated int) bool {
	return r.limit > 0 && translated >= r.limit
}

// save は翻訳結果を保存する。保存エラーは DB 側の問題で翻訳自体は成功して
// いるため、連続失敗のカウントに入れない
func (r *translateRun) save(c UntranslatedCluster, titleJa, summaryJa string) bool {
	if err := r.store.MarkTranslated(c.ID, titleJa, summaryJa); err != nil {
		log.Printf("%s save (cluster %s): %v", r.prefix, truncate(c.Title, 40), err)
		return false
	}
	return true
}

func (r *translateRun) markFailed(c UntranslatedCluster) {
	if err := r.store.MarkFailed(c.ID); err != nil {
		log.Printf("mark failed (cluster %s): %v", truncate(c.Title, 40), err)
	}
}

// RunTranslateOnly retries untranslated clusters without fetching new
// batches. Kagi News ships new batches about once a day, but retrying
// failures only daily would leave them stranded for up to a day, so the
// resident server runs this hourly. It returns an empty string when there
// is nothing to translate, so the hourly scheduler can stay silent.
func RunTranslateOnly(cfg *Config, store *Store, pair *TranslatorPair) string {
	release, err := refreshLock(cfg)
	if err != nil {
		return "another refresh is already running"
	}
	defer release()
	exclude := untranslatedExclude(cfg)
	pending, err := store.UntranslatedAll(exclude)
	if err != nil {
		return fmt.Sprintf("list untranslated: %v", err)
	}
	chaosLine := translateChaos(store, pair)
	if len(pending) == 0 && chaosLine == "" {
		return ""
	}
	start := time.Now()
	translated, failures, fallbackUsed := translateCatchUp(store, pair, exclude, catchUpLimit)
	out := fmt.Sprintf("translate sweep done in %s: %s", time.Since(start).Round(time.Second), translateReportLine(translated, fallbackUsed, failures))
	if chaosLine != "" {
		out += "; " + chaosLine
	}
	log.Print(out)
	return out
}

// translateCatchUp translates untranslated clusters of older batches (the
// caller excludes categories not marked for translation). It stops after
// 3 consecutive final failures, like translatePending.
func translateCatchUp(store *Store, pair *TranslatorPair, excludeFiles []string, limit int) (translated, failures, fallbackUsed int) {
	pending, err := store.UntranslatedAll(excludeFiles)
	if err != nil {
		log.Printf("list leftovers: %v", err)
		return 0, 0, 0
	}
	run := &translateRun{
		store:     store,
		primary:   pair.Primary,
		fallback:  pair.Fallback,
		prefix:    "catch-up",
		limit:     limit,
		maxConsec: maxConsecutiveFailures,
	}
	translated, failures = run.run(pending)
	return translated, failures, run.fallbackUsed
}

// translateReportLine は翻訳結果の報告文を作る。フォールバックでの翻訳が
// あったときだけ内訳を出す
func translateReportLine(translated, fallbackUsed, failures int) string {
	out := fmt.Sprintf("translated %d clusters", translated)
	if fallbackUsed > 0 {
		out += fmt.Sprintf(" (%d via fallback)", fallbackUsed)
	}
	if failures > 0 {
		out += fmt.Sprintf(", %d failures (retried next run)", failures)
	}
	return out
}

// RunBackfill translates every untranslated cluster across all batches,
// excluding categories not marked for translation, and returns a report.
// It is the one-shot mode for cleaning up leftovers such as clusters the
// primary model permanently refused before the fallback translator existed.
func RunBackfill(cfg *Config, store *Store) string {
	release, err := refreshLock(cfg)
	if err != nil {
		return "another refresh is already running"
	}
	defer release()
	pair, err := NewTranslatorForConfig(cfg)
	if err != nil {
		return fmt.Sprintf("translator init: %v", err)
	}
	// 自動リトライが見切りをつけたクラスタももう一度試す
	if err := store.ClearAttempts(); err != nil {
		return fmt.Sprintf("clear attempts: %v", err)
	}
	exclude := untranslatedExclude(cfg)
	pending, err := store.UntranslatedAll(exclude)
	if err != nil {
		return fmt.Sprintf("list untranslated: %v", err)
	}
	start := time.Now()
	run := &translateRun{
		store:    store,
		primary:  pair.Primary,
		fallback: pair.Fallback,
		prefix:   "backfill",
		// バックフィルは手動の 1 回きり実行なので打ち切りなしで全件回す
	}
	translated, failures := run.run(pending)
	out := fmt.Sprintf("backfill done in %s: %s", time.Since(start).Round(time.Second), translateReportLine(translated, run.fallbackUsed, failures))
	if chaosLine := translateChaos(store, pair); chaosLine != "" {
		out += "; " + chaosLine
	}
	return out
}

// chaosTranslateTitle は緊張指数の説明を翻訳するときのダミー見出し。翻訳器の
// 入力は「見出し+要約」の組のため、説明文を SUMMARY 側に通す。この見出しは
// 使わないので日本語の固定語とする（FM の出力検証が日本語を要求するため）
const chaosTranslateTitle = "世界の緊張指数"

// translateChaos runs the tension-index description through the same chain
// (primary → fallback) as the clusters. 1 日 1 件なので失敗はリトライせず次の
// 実行に委ねる。見切りはクラスタと同じ maxTranslateAttempts で行い、
// -backfill でリセットする。何もすることがなければ空文字を返す
func translateChaos(store *Store, pair *TranslatorPair) string {
	pending, err := store.UntranslatedChaos()
	if err != nil {
		log.Printf("list untranslated chaos: %v", err)
		return ""
	}
	if pending == nil {
		return ""
	}
	_, ja, err := pair.Primary.Translate(context.Background(), chaosTranslateTitle, pending.Description)
	if err != nil {
		log.Printf("translate chaos (primary): %v", err)
		if pair.Fallback != nil {
			_, ja, err = pair.Fallback.Translate(context.Background(), chaosTranslateTitle, pending.Description)
			// モデルをメモリから即時解放する（translateRun と同じ規律）
			if u, ok := pair.Fallback.(Unloader); ok {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				if uerr := u.Unload(ctx); uerr != nil {
					log.Printf("chaos fallback unload: %v", uerr)
				}
				cancel()
			}
		}
	}
	if err != nil {
		log.Printf("translate chaos: %v", err)
		if ferr := store.MarkChaosFailed(); ferr != nil {
			log.Printf("mark chaos failed: %v", ferr)
		}
		return ""
	}
	if serr := store.MarkChaosTranslated(ja); serr != nil {
		return fmt.Sprintf("chaos: save translation: %v", serr)
	}
	return "chaos: translated tension index description"
}

// translatePending translates untranslated clusters of a batch in display
// order. The list is snapshotted first so that a failed cluster does not
// block the rest of the category: failures are left for the next run.
// Consecutive final failures stop the category early to avoid burning time
// on a broken model state.
func translatePending(store *Store, pair *TranslatorPair, batchID int64) (translated, failures, fallbackUsed int) {
	pending, err := store.UntranslatedClusters(batchID)
	if err != nil {
		log.Printf("list pending: %v", err)
		return 0, 0, 0
	}
	run := &translateRun{
		store:     store,
		primary:   pair.Primary,
		fallback:  pair.Fallback,
		prefix:    "translate",
		maxConsec: maxConsecutiveFailures,
	}
	translated, failures = run.run(pending)
	return translated, failures, run.fallbackUsed
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func join(parts []string, sep string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += sep
		}
		out += p
	}
	return out
}
