package kaginews

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// serveShasetsu starts an httptest server and points shasetsuBaseURL at it, so
// that FetchShasetsu is exercised without touching shasetsu.jp.
func serveShasetsu(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	old := shasetsuBaseURL
	shasetsuBaseURL = srv.URL + "/"
	t.Cleanup(func() { shasetsuBaseURL = old })
}

// dayPage は shasetsu.jp の日次ページを模したfixture。実ページの構造（
// h4 + table、自己閉じ風の <a/>、全角空白入り見出し、実体参照）を保つ
const dayPage = `<!DOCTYPE html>
<html>
<head><title>2026年12月31日の社説一覧 - 社説読み比べサイト</title></head>
<body>
  <div id="header"><h2><a href="/">社説読み比べサイト</a></h2></div>
  <div class="container">
    <div class="head"><h3>2026年12月31日の社説一覧</h3></div>
    <div class="nav"><span><a href="/2026/20261230/" class="btn">◀ 2026年12月30日</a></span></div>
    <h4>全国紙</h4>
    <table>
      <tr>
        <td><a href="/publisher/yomiuri/"/>読売新聞</a></td>
        <td><a href="https://www.yomiuri.co.jp/editorial/20261230-GYT1T00330/" target="_blank"/>能登地震３年　住宅整備の遅れを解消せねば</a></td>
      </tr>
      <tr>
        <td><a href="/publisher/asahi/"/>朝日新聞</a></td>
        <td><a href="https://www.asahi.com/articles/DA3S16618127.html" target="_blank"/>内面に向き合う　「私」は&nbsp;ただの情報なのか</a></td>
      </tr>
    </table>
    <h4>地方紙</h4>
    <table>
      <tr>
        <td><a href="/publisher/shinmai/"/>信濃毎日新聞</a></td>
        <td><a href="https://www.shinmai.co.jp/news/article/gf01dcqb3ampokgmr5rqrmi0" target="_blank"/>高市政治この一年　「女性首相」の煙幕を払うと</a></td>
      </tr>
    </table>
    <h4>専門紙</h4>
    <table>
    </table>
    <h4>会員登録しないと読めない</h4>
    <table>
      <tr>
        <td><a href="/publisher/kahoku/"/>河北新報</a></td>
        <td><a href="https://kahoku.news/articles/JY77YQ6GQGKHN.html" target="_blank"/>ＡＩ時代の情報流出　対策徹底で正しく恐れよう</a></td>
      </tr>
    </table>
  </div>
</body>
</html>`

// emptyPage は見出しと空テーブルだけのページ。新聞の休刊日など、
// 社説が 1 本も載っていない日を模す
const emptyPage = `<html><body><div class="container">
<h4>全国紙</h4><table></table>
<h4>会員登録しないと読めない</h4><table></table>
</div></body></html>`

func jstDay(t *testing.T, y int, m time.Month, d int) time.Time {
	t.Helper()
	return time.Date(y, m, d, 18, 30, 0, 0, jst)
}

func TestFetchShasetsuToday(t *testing.T) {
	serveShasetsu(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/2026/20261231/" {
			t.Errorf("unexpected request path: %s", r.URL.Path)
		}
		w.Write([]byte(dayPage))
	})
	batch, raws, err := FetchShasetsu(jstDay(t, 2026, time.December, 31))
	if err != nil {
		t.Fatalf("FetchShasetsu: %v", err)
	}
	if batch.Category != "shasetsu.json" {
		t.Errorf("category = %q, want shasetsu.json", batch.Category)
	}
	// timestamp は JST の当日 0 時。バッチの冪等性はこの日付で決まる
	want := time.Date(2026, time.December, 31, 0, 0, 0, 0, jst).Unix()
	if batch.Timestamp != want {
		t.Errorf("timestamp = %d, want %d", batch.Timestamp, want)
	}
	if len(batch.Clusters) != 4 || len(raws) != 4 {
		t.Fatalf("want 4 clusters, got %d (raw %d)", len(batch.Clusters), len(raws))
	}
	c := batch.Clusters[0]
	if c.ClusterNumber != 1 || c.Title != "能登地震３年　住宅整備の遅れを解消せねば" {
		t.Errorf("unexpected first cluster: %+v", c)
	}
	a := c.Articles[0]
	if a.Publisher != "読売新聞" || a.Domain != "yomiuri.co.jp" || a.Date != "2026-12-31" {
		t.Errorf("unexpected article: %+v", a)
	}
	if a.Link != "https://www.yomiuri.co.jp/editorial/20261230-GYT1T00330/" {
		t.Errorf("unexpected link: %s", a.Link)
	}
	// 専門紙の空テーブルは飛ばし、会員限定の行も数に入る
	if batch.Clusters[3].Articles[0].Publisher != "河北新報" {
		t.Errorf("unexpected last cluster: %+v", batch.Clusters[3])
	}
	// 実体参照がデコードされ、title は素の文字列になる（&nbsp; は
	// U+00A0 に落ちるため、リテラルの & は残らない）
	if strings.Contains(batch.Clusters[1].Title, "&") {
		t.Errorf("entity not decoded: %q", batch.Clusters[1].Title)
	}
	// raw は保存用の JSON 文字列。publisher を含むこと
	if !strings.Contains(raws[0], `"publisher":"読売新聞"`) {
		t.Errorf("raw cluster JSON lacks publisher: %.120s", raws[0])
	}
}

func TestFetchShasetsuFallsBackToYesterday(t *testing.T) {
	var requested []string
	serveShasetsu(t, func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.Path)
		if r.URL.Path == "/2027/20270101/" {
			// 新年最初の日次ページはまだ作られていない
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Write([]byte(dayPage))
	})
	batch, _, err := FetchShasetsu(jstDay(t, 2027, time.January, 1))
	if err != nil {
		t.Fatalf("FetchShasetsu: %v", err)
	}
	if batch.Timestamp != time.Date(2026, time.December, 31, 0, 0, 0, 0, jst).Unix() {
		t.Errorf("timestamp = %d, want 2026-12-31 midnight", batch.Timestamp)
	}
	want := []string{"/2027/20270101/", "/2026/20261231/"}
	if strings.Join(requested, " ") != strings.Join(want, " ") {
		t.Errorf("requested %v, want %v", requested, want)
	}
}

func TestFetchShasetsuNoEditorialsBothDays(t *testing.T) {
	serveShasetsu(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(emptyPage))
	})
	// 両日とも 0 行ならエラー。既存バッチは latest のまま表示される
	if _, _, err := FetchShasetsu(jstDay(t, 2026, time.December, 31)); err == nil {
		t.Error("want error when both days have no editorials")
	}
}

func TestParseShasetsuIgnoresRowsWithoutEditorialLink(t *testing.T) {
	page := `<h4>全国紙</h4><table><tr><td><a href="/publisher/x/"/>某新聞</a></td><td>リンク切れ</td></tr></table>`
	entries, err := parseShasetsu(page)
	if err != nil {
		t.Fatalf("parseShasetsu: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("want 0 entries, got %+v", entries)
	}
}
