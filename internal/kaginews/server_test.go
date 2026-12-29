package kaginews

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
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
