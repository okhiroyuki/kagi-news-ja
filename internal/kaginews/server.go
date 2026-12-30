package kaginews

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// server serves the PWA and its JSON API.
type server struct {
	cfg        *Config
	store      *Store
	trans      Translator
	refreshMu  sync.Mutex
	refreshing bool
	lastResult string
}

func NewServer(cfg *Config, store *Store) *server {
	trans, err := NewTranslatorForConfig(cfg)
	if err != nil {
		log.Fatalf("translator: %v", err)
	}
	return &server{cfg: cfg, store: store, trans: trans}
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
// catch-up (idempotent, same as the old agent's RunAtLoad), then every day at
// 0:30 local time, matching the Kagi News update cadence (around noon UTC).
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
			next := time.Date(now.Year(), now.Month(), now.Day(), 0, 30, 0, 0, now.Location())
			if !next.After(now) {
				next = next.Add(24 * time.Hour)
			}
			time.Sleep(time.Until(next))
			// A tick missed while the Mac was asleep fires late on wake; a
			// manual refresh in progress is skipped and retried next day, or
			// can be run via /api/refresh.
			s.tryStartRefresh()
		}
	}()
}

func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	state := "idle"
	if s.refreshing {
		state = "running"
	}
	writeJSON(w, map[string]string{"state": state, "last_result": s.lastResult})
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
// not leave holes in the news.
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
		batch, raws, err := FetchBatch(cat.File)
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
		n, fails := translatePending(store, trans, batchID)
		if fails > 0 {
			report = append(report, fmt.Sprintf("%s: translated %d clusters, %d failures (retried next run)", cat.Name, n, fails))
		} else {
			report = append(report, fmt.Sprintf("%s: translated %d clusters", cat.Name, n))
		}
	}
	// 旧バッチに残った未翻訳は最新バッチの処理対象外なので、ここで
	// 巻き取る。新バッチの到着で「次の実行で再試行」が失われるのを防ぐ
	exclude := untranslatedExclude(cfg)
	caught, caughtFails := translateCatchUp(store, trans, exclude, catchUpLimit)
	if caught > 0 || caughtFails > 0 {
		report = append(report, fmt.Sprintf("leftovers: translated %d clusters, %d failures", caught, caughtFails))
	}
	out := fmt.Sprintf("refresh done in %s: %s", time.Since(start).Round(time.Second), join(report, "; "))
	log.Print(out)
	return out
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

// RunTranslateOnly retries untranslated clusters without fetching new
// batches. Kagi News ships new batches about once a day, but retrying
// failures only daily would leave them stranded for up to a day, so the
// resident server runs this hourly. It returns an empty string when there
// is nothing to translate, so the hourly scheduler can stay silent.
func RunTranslateOnly(cfg *Config, store *Store, trans Translator) string {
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
	if len(pending) == 0 {
		return ""
	}
	start := time.Now()
	translated, failures := translateCatchUp(store, trans, exclude, catchUpLimit)
	out := fmt.Sprintf("translate sweep done in %s: translated %d clusters, %d failures", time.Since(start).Round(time.Second), translated, failures)
	log.Print(out)
	return out
}

// translateCatchUp translates untranslated clusters of older batches (the
// caller excludes categories not marked for translation). It stops after
// 3 consecutive failures, like translatePending.
func translateCatchUp(store *Store, trans Translator, excludeFiles []string, limit int) (translated, failures int) {
	pending, err := store.UntranslatedAll(excludeFiles)
	if err != nil {
		log.Printf("list leftovers: %v", err)
		return 0, 0
	}
	consecutive := 0
	for _, c := range pending {
		if translated >= limit {
			return translated, failures
		}
		titleJa, summaryJa, err := trans.Translate(context.Background(), c.Title, c.Summary)
		if err != nil {
			failures++
			consecutive++
			log.Printf("catch-up (cluster %s): %v", truncate(c.Title, 40), err)
			if err := store.MarkFailed(c.ID); err != nil {
				log.Printf("mark failed (cluster %s): %v", truncate(c.Title, 40), err)
			}
			if consecutive >= 3 {
				log.Printf("3 consecutive failures, stopping catch-up")
				return translated, failures
			}
			continue
		}
		consecutive = 0
		if err := store.MarkTranslated(c.ID, titleJa, summaryJa); err != nil {
			log.Printf("catch-up save (cluster %s): %v", truncate(c.Title, 40), err)
			failures++
			continue
		}
		translated++
	}
	return translated, failures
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
	trans, err := NewTranslatorForConfig(cfg)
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
	translated, failures := 0, 0
	for _, c := range pending {
		titleJa, summaryJa, err := trans.Translate(context.Background(), c.Title, c.Summary)
		if err != nil {
			failures++
			log.Printf("backfill (cluster %s): %v", truncate(c.Title, 40), err)
			continue
		}
		if err := store.MarkTranslated(c.ID, titleJa, summaryJa); err != nil {
			failures++
			log.Printf("backfill save (cluster %s): %v", truncate(c.Title, 40), err)
			continue
		}
		translated++
	}
	return fmt.Sprintf("backfill done in %s: translated %d clusters, %d failures", time.Since(start).Round(time.Second), translated, failures)
}

// translatePending translates untranslated clusters of a batch in display
// order. The list is snapshotted first so that a failed cluster does not
// block the rest of the category: failures are left for the next run.
// It stops after 3 consecutive failures to avoid burning time on a broken
// model state.
func translatePending(store *Store, trans Translator, batchID int64) (translated, failures int) {
	pending, err := store.UntranslatedClusters(batchID)
	if err != nil {
		log.Printf("list pending: %v", err)
		return 0, 0
	}
	consecutive := 0
	for _, c := range pending {
		titleJa, summaryJa, err := trans.Translate(context.Background(), c.Title, c.Summary)
		if err != nil {
			failures++
			consecutive++
			log.Printf("translate (cluster %s): %v", truncate(c.Title, 40), err)
			if err := store.MarkFailed(c.ID); err != nil {
				log.Printf("mark failed (cluster %s): %v", truncate(c.Title, 40), err)
			}
			if consecutive >= 3 {
				log.Printf("3 consecutive failures, stopping this category")
				return translated, failures
			}
			continue
		}
		consecutive = 0
		if err := store.MarkTranslated(c.ID, titleJa, summaryJa); err != nil {
			log.Printf("save translation (cluster %s): %v", truncate(c.Title, 40), err)
			failures++
			continue
		}
		translated++
	}
	return translated, failures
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
