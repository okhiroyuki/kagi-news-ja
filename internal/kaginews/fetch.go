package kaginews

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// newsBaseURL は Kagi News のバッチ置き場。テストが httptest サーバーへ
// 向け替えできるように var にしている（本番コードは書き換えない）
var newsBaseURL = "https://news.kagi.com/"

// Article is one original news link inside a cluster.
type Article struct {
	Title  string `json:"title"`
	Link   string `json:"link"`
	Domain string `json:"domain"`
	Date   string `json:"date"`
	// Publisher は shasetsu.jp の一覧行が持つ新聞社名。Kagi News 由来の
	// 記事にはないため省略される（UI はあれば domain の代わりに出す）
	Publisher string `json:"publisher,omitempty"`
}

// KagiCluster is the subset of a cluster we rely on. The full JSON is stored
// verbatim in the database.
type KagiCluster struct {
	ClusterNumber int       `json:"cluster_number"`
	Title         string    `json:"title"`
	ShortSummary  string    `json:"short_summary"`
	Articles      []Article `json:"articles"`
}

// ChaosDriver is one story Kagi News cites as a driver of the tension score.
type ChaosDriver struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// ChaosIndex is the World Tension Index (a daily 0-100 score of global
// tension) that Kagi News publishes at api/batches/latest/chaos. It is
// computed separately from the batch files and carries no batch timestamp;
// LastUpdated is its freshness marker instead.
type ChaosIndex struct {
	Score       int           `json:"chaosIndex"`
	Description string        `json:"chaosDescription"`
	LastUpdated string        `json:"chaosLastUpdated"`
	Drivers     []ChaosDriver `json:"drivers"`
}

// FetchChaos downloads the latest World Tension Index. A missing description
// is an error: the score alone is not enough to store.
func FetchChaos() (*ChaosIndex, error) {
	resp, err := httpClient.Get(newsBaseURL + "api/batches/latest/chaos")
	if err != nil {
		return nil, fmt.Errorf("get chaos: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get chaos: status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read chaos: %w", err)
	}
	var c ChaosIndex
	if err := json.Unmarshal(body, &c); err != nil {
		return nil, fmt.Errorf("parse chaos: %w", err)
	}
	if c.Description == "" {
		return nil, fmt.Errorf("chaos: empty description")
	}
	return &c, nil
}

// KagiBatch is one category file's payload.
type KagiBatch struct {
	Category  string        `json:"category"`
	Timestamp int64         `json:"timestamp"`
	Clusters  []KagiCluster `json:"clusters"`
}

var httpClient = &http.Client{Timeout: 30 * time.Second}

// FetchBatch downloads and parses one category file. It returns the parsed
// batch and each cluster's verbatim JSON for storage.
func FetchBatch(file string) (*KagiBatch, []string, error) {
	resp, err := httpClient.Get(newsBaseURL + file)
	if err != nil {
		return nil, nil, fmt.Errorf("get %s: %w", file, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("get %s: status %d", file, resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", file, err)
	}
	var batch KagiBatch
	if err := json.Unmarshal(body, &batch); err != nil {
		return nil, nil, fmt.Errorf("parse %s: %w", file, err)
	}
	if batch.Timestamp == 0 || len(batch.Clusters) == 0 {
		return nil, nil, fmt.Errorf("%s: empty batch (ts=%d, clusters=%d)", file, batch.Timestamp, len(batch.Clusters))
	}
	var raws struct {
		Clusters []json.RawMessage `json:"clusters"`
	}
	if err := json.Unmarshal(body, &raws); err != nil || len(raws.Clusters) != len(batch.Clusters) {
		return nil, nil, fmt.Errorf("parse %s: cluster raw JSON mismatch", file)
	}
	out := make([]string, len(raws.Clusters))
	for i, r := range raws.Clusters {
		out[i] = string(r)
	}
	return &batch, out, nil
}
