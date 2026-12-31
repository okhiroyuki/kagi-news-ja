package kaginews

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// shasetsuBaseURL は社説読み比べサイト（shasetsu.jp）のルート。テストが
// httptest サーバーへ向け替えできるように var にしている（本番コードは
// 書き換えない）。Kagi News 同様、URL は日付から組み立てられる
var shasetsuBaseURL = "https://shasetsu.jp/"

// jst は社説ページの URL とバッチ timestamp を確定するためのタイムゾーン。
// サーバーのローカルタイムゾーンに依存せず、日本の日付で考える
var jst = mustLoadJST()

func mustLoadJST() *time.Location {
	loc, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		return time.FixedZone("JST", 9*60*60)
	}
	return loc
}

// ShasetsuEntry is one editorial row on shasetsu.jp's daily page.
type ShasetsuEntry struct {
	Section   string // h4 見出し（全国紙・ブロック紙・地方紙…）
	Publisher string // 新聞社名（td の 1 つ目の a のテキスト）
	Title     string // 社説見出し（td の 2 つ目の a のテキスト）
	Link      string // 各社サイトの本文 URL
}

// FetchShasetsu fetches the day's editorial list from shasetsu.jp and converts
// it to the Kagi batch shape, so the rest of the pipeline (SQLite, PWA,
// read-state) needs no changes.
//
// shasetsu.jp updates a day page gradually as papers publish, so fetching
// today's page before the evening yields a partial list. When today's page is
// empty or missing, fall back to yesterday's, which is complete by then. The
// nightly run therefore acts as catch-up and stays a no-op when the evening
// run already stored the day.
func FetchShasetsu(now time.Time) (*KagiBatch, []string, error) {
	today := now.In(jst)
	batch, raws, err := fetchShasetsuDay(today)
	if err == nil {
		return batch, raws, nil
	}
	yesterday, yesterdayRaws, yesterdayErr := fetchShasetsuDay(today.AddDate(0, 0, -1))
	if yesterdayErr == nil {
		return yesterday, yesterdayRaws, nil
	}
	return nil, nil, err // 今日の失敗を主な原因として返す
}

// fetchShasetsuDay fetches one date's page. Timestamp is that date's midnight
// JST, so the batch idempotence guard (UNIQUE(category, batch_ts)) keys on the
// editorial date, not on fetch time.
func fetchShasetsuDay(day time.Time) (*KagiBatch, []string, error) {
	url := fmt.Sprintf("%s%d/%d%02d%02d/", shasetsuBaseURL, day.Year(), day.Year(), int(day.Month()), day.Day())
	resp, err := httpClient.Get(url)
	if err != nil {
		return nil, nil, fmt.Errorf("get %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("get %s: status %d", url, resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", url, err)
	}
	entries, err := parseShasetsu(string(body))
	if err != nil {
		return nil, nil, fmt.Errorf("parse %s: %w", url, err)
	}
	if len(entries) == 0 {
		return nil, nil, fmt.Errorf("%s: no editorials (page may not exist yet)", url)
	}
	return shasetsuBatch(day, entries), clusterJSONs(shasetsuClusters(day, entries)), nil
}

// shasetsuBatch converts entries into the Kagi batch shape. One cluster holds
// one editorial; the paper name rides on the article as publisher, and the UI
// prefers it over the domain when present.
func shasetsuBatch(day time.Time, entries []ShasetsuEntry) *KagiBatch {
	ts := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, jst).Unix()
	return &KagiBatch{
		Category:  "shasetsu.json",
		Timestamp: ts,
		Clusters:  shasetsuClusters(day, entries),
	}
}

func shasetsuClusters(day time.Time, entries []ShasetsuEntry) []KagiCluster {
	// 記事日付はリンクからは取れないため、URL に使った日付を入れる
	date := day.Format("2006-01-02")
	clusters := make([]KagiCluster, 0, len(entries))
	for i, e := range entries {
		clusters = append(clusters, KagiCluster{
			ClusterNumber: i + 1,
			Title:         e.Title,
			ShortSummary:  "",
			Articles: []Article{{
				Title:     e.Title,
				Link:      e.Link,
				Domain:    domainOf(e.Link),
				Date:      date,
				Publisher: e.Publisher,
			}},
		})
	}
	return clusters
}

// clusterJSONs marshals each cluster to a verbatim JSON string, mirroring how
// FetchBatch keeps the source JSON for storage.
func clusterJSONs(clusters []KagiCluster) []string {
	out := make([]string, len(clusters))
	for i, c := range clusters {
		b, err := json.Marshal(c)
		if err != nil {
			continue // KagiCluster は JSON 互換なので起こりえない
		}
		out[i] = string(b)
	}
	return out
}

// parseShasetsu walks the day page in document order: each h4 starts a
// section, and each row of the tables that follow is one editorial. The page
// is machine-generated and its anchor tags carry a stray self-closing slash
// (<a href="..."/>text</a>), which golang.org/x/net/html treats as an ordinary
// opening tag, so the text stays inside the anchor.
func parseShasetsu(page string) ([]ShasetsuEntry, error) {
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		return nil, err
	}
	var entries []ShasetsuEntry
	var section string
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "h4":
				section = nodeText(n)
			case "tr":
				if e, ok := parseShasetsuRow(n); ok && section != "" {
					e.Section = section
					entries = append(entries, e)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return entries, nil
}

// parseShasetsuRow reads a <tr> with two cells: paper name and editorial
// link. Rows without two anchors (the page has none today, but the parser
// stays tolerant) are skipped.
func parseShasetsuRow(tr *html.Node) (ShasetsuEntry, bool) {
	var e ShasetsuEntry
	cells := 0
	for td := firstDescendant(tr, "td"); td != nil; td = nextSiblingTag(td, "td") {
		a := firstDescendant(td, "a")
		if a == nil {
			return ShasetsuEntry{}, false
		}
		href := attr(a, "href")
		switch cells {
		case 0:
			e.Publisher = strings.TrimSpace(nodeText(a))
		case 1:
			if href == "" {
				return ShasetsuEntry{}, false
			}
			e.Link = href
			e.Title = strings.TrimSpace(nodeText(a))
		}
		cells++
	}
	if cells < 2 || e.Publisher == "" || e.Title == "" || e.Link == "" {
		return ShasetsuEntry{}, false
	}
	return e, true
}

// nodeText concatenates the direct text of an element.
func nodeText(n *html.Node) string {
	var sb strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			sb.WriteString(c.Data)
		}
	}
	return sb.String()
}

func firstDescendant(n *html.Node, tag string) *html.Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data == tag {
			return c
		}
		if d := firstDescendant(c, tag); d != nil {
			return d
		}
	}
	return nil
}

func nextSiblingTag(n *html.Node, tag string) *html.Node {
	for s := n.NextSibling; s != nil; s = s.NextSibling {
		if s.Type == html.ElementNode && s.Data == tag {
			return s
		}
	}
	return nil
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// domainOf strips a leading www. so the article domain matches the editorial
// site's host.
func domainOf(link string) string {
	u, err := url.Parse(link)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := u.Hostname()
	return strings.TrimPrefix(host, "www.")
}
