package kaginews

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// serveBatch starts an httptest server and points newsBaseURL at it, so that
// FetchBatch is exercised without touching news.kagi.com.
func serveBatch(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	old := newsBaseURL
	newsBaseURL = srv.URL + "/"
	t.Cleanup(func() { newsBaseURL = old })
}

const twoClusterBody = `{"category":"world","timestamp":1700000000,"clusters":[
  {"cluster_number":1,"title":"T1","short_summary":"S1","articles":[{"title":"a","link":"https://x.example/1","domain":"x.example","date":"2026-01-01"}]},
  {"cluster_number":2,"title":"T2","short_summary":"S2","articles":[]}
]}`

func TestFetchBatchOK(t *testing.T) {
	serveBatch(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/world.json" {
			t.Errorf("unexpected request path: %s", r.URL.Path)
		}
		w.Write([]byte(twoClusterBody))
	})
	batch, raws, err := FetchBatch("world.json")
	if err != nil {
		t.Fatalf("FetchBatch: %v", err)
	}
	if batch.Category != "world" || batch.Timestamp != 1700000000 {
		t.Errorf("unexpected header fields: %+v", batch)
	}
	if len(batch.Clusters) != 2 || len(raws) != 2 {
		t.Fatalf("want 2 clusters, got %d (raw %d)", len(batch.Clusters), len(raws))
	}
	c := batch.Clusters[0]
	if c.ClusterNumber != 1 || c.Title != "T1" || len(c.Articles) != 1 || c.Articles[0].Domain != "x.example" {
		t.Errorf("unexpected first cluster: %+v", c)
	}
	// raw は JSON 文字列としてそのまま保存される。パース結果でなく原文を見る
	if !strings.Contains(raws[0], `"cluster_number":1`) {
		t.Errorf("raw cluster JSON not preserved verbatim: %.80s", raws[0])
	}
}

func TestFetchBatchNonOKStatus(t *testing.T) {
	serveBatch(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	})
	_, _, err := FetchBatch("world.json")
	if err == nil || !strings.Contains(err.Error(), "status 502") {
		t.Errorf("want status 502 error, got %v", err)
	}
}

func TestFetchBatchBadJSON(t *testing.T) {
	serveBatch(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("not json"))
	})
	_, _, err := FetchBatch("world.json")
	if err == nil || !strings.Contains(err.Error(), "parse") {
		t.Errorf("want parse error, got %v", err)
	}
}

func TestFetchBatchEmptyBatch(t *testing.T) {
	for name, body := range map[string]string{
		"zero timestamp": `{"category":"world","timestamp":0,"clusters":[{"cluster_number":1,"title":"T","short_summary":"S"}]}`,
		"no clusters":    `{"category":"world","timestamp":1700000000,"clusters":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			serveBatch(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Write([]byte(body))
			})
			_, _, err := FetchBatch("world.json")
			if err == nil || !strings.Contains(err.Error(), "empty batch") {
				t.Errorf("want empty batch error, got %v", err)
			}
		})
	}
}
