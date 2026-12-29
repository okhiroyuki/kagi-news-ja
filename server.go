package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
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

func newServer(cfg *Config, store *Store) *server {
	trans, err := NewFMTranslator()
	if err != nil {
		log.Fatalf("translator: %v", err)
	}
	return &server{cfg: cfg, store: store, trans: trans}
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	if !s.refreshMu.TryLock() {
		writeJSON(w, map[string]string{"state": "already_running"})
		return
	}
	s.refreshMu.Unlock()
	if s.refreshing {
		writeJSON(w, map[string]string{"state": "already_running"})
		return
	}
	s.refreshing = true
	go func() {
		defer func() {
			s.refreshMu.Lock()
			s.refreshing = false
			s.refreshMu.Unlock()
		}()
		s.lastResult = runRefresh(s.cfg, s.store)
	}()
	writeJSON(w, map[string]string{"state": "started"})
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

// runRefresh fetches every configured category and translates what is new.
// It is used by the server's /api/refresh endpoint and by `server -refresh`
// (the launchd one-shot mode).
func runRefresh(cfg *Config, store *Store) string {
	trans, err := NewFMTranslator()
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
		if prevTs == batch.Timestamp {
			report = append(report, fmt.Sprintf("%s: unchanged (ts=%d)", cat.Name, batch.Timestamp))
			continue
		}
		batchID, err := store.InsertBatch(cat.File, batch, raws)
		if err != nil {
			report = append(report, fmt.Sprintf("%s: store error: %v", cat.Name, err))
			continue
		}
		if batchID == 0 {
			report = append(report, fmt.Sprintf("%s: unchanged (ts=%d)", cat.Name, batch.Timestamp))
			continue
		}
		if !cat.Translate {
			report = append(report, fmt.Sprintf("%s: new batch (%d clusters, no translation)", cat.Name, len(batch.Clusters)))
			continue
		}
		n := 0
		for {
			pending, err := store.UntranslatedClusters(batchID)
			if err != nil {
				report = append(report, fmt.Sprintf("%s: list error: %v", cat.Name, err))
				break
			}
			if len(pending) == 0 {
				break
			}
			c := pending[0]
			titleJa, summaryJa, err := trans.Translate(context.Background(), c.Title, c.Summary)
			if err != nil {
				report = append(report, fmt.Sprintf("%s: translate error (cluster %s): %v", cat.Name, truncate(c.Title, 40), err))
				break
			}
			if err := store.MarkTranslated(c.ID, titleJa, summaryJa); err != nil {
				report = append(report, fmt.Sprintf("%s: save error: %v", cat.Name, err))
				break
			}
			n++
		}
		report = append(report, fmt.Sprintf("%s: new batch, translated %d/%d clusters", cat.Name, n, len(batch.Clusters)))
	}
	out := fmt.Sprintf("refresh done in %s: %s", time.Since(start).Round(time.Second), join(report, "; "))
	log.Print(out)
	return out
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
