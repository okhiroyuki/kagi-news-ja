package kaginews

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store wraps the SQLite database.
type Store struct {
	db *sql.DB
}

// OpenDB opens (and creates) the database and applies the schema.
func OpenDB(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS batches (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  category   TEXT    NOT NULL,
  batch_ts   INTEGER NOT NULL,
  fetched_at INTEGER NOT NULL,
  UNIQUE(category, batch_ts)
);
CREATE TABLE IF NOT EXISTS clusters (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  batch_id       INTEGER NOT NULL REFERENCES batches(id),
  cluster_number INTEGER NOT NULL,
  title          TEXT    NOT NULL,
  title_ja       TEXT,
  summary        TEXT    NOT NULL,
  summary_ja     TEXT,
  translated_at  INTEGER,
  raw            TEXT    NOT NULL,
  UNIQUE(batch_id, cluster_number)
);
CREATE TABLE IF NOT EXISTS latest (
  category TEXT    PRIMARY KEY,
  batch_id INTEGER NOT NULL REFERENCES batches(id)
);
CREATE TABLE IF NOT EXISTS chaos (
  id             INTEGER PRIMARY KEY CHECK (id = 1),
  score          INTEGER NOT NULL,
  description    TEXT    NOT NULL,
  description_ja TEXT,
  last_updated   TEXT    NOT NULL,
  drivers        TEXT    NOT NULL,
  attempts       INTEGER NOT NULL DEFAULT 0,
  fetched_at     INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS read_state (
  category TEXT    PRIMARY KEY,
  batch_ts INTEGER NOT NULL,
  numbers  TEXT    NOT NULL
);`)
	if err != nil {
		return err
	}
	// 既存DBへの追加。既に列があるときは無視する
	_, err = s.db.Exec(`ALTER TABLE clusters ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	return nil
}

// LatestBatchTimestamp returns the timestamp of the latest stored batch for a
// category, or 0 when nothing is stored yet.
func (s *Store) LatestBatchTimestamp(category string) (int64, error) {
	var ts int64
	err := s.db.QueryRow(`
SELECT b.batch_ts FROM latest l JOIN batches b ON b.id = l.batch_id
WHERE l.category = ?`, category).Scan(&ts)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return ts, err
}

// InsertBatch stores a new batch and marks it as the latest for its category.
// The idempotence guard is the UNIQUE(category, batch_ts) constraint: an
// already-stored batch is a no-op.
func (s *Store) InsertBatch(category string, batch *KagiBatch, rawClusters []string) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(`INSERT INTO batches (category, batch_ts, fetched_at) VALUES (?, ?, ?)
ON CONFLICT(category, batch_ts) DO NOTHING`,
		category, batch.Timestamp, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	// conflict で 1 行も入らなかったときは no-op。LastInsertId は conflict 時に
	// 直前の rowid を返すことがあるため、行数で判定する
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if affected == 0 { // conflict: batch already stored
		return 0, nil
	}
	batchID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for i, c := range batch.Clusters {
		raw := ""
		if i < len(rawClusters) {
			raw = rawClusters[i]
		}
		if _, err := tx.Exec(`INSERT INTO clusters
(batch_id, cluster_number, title, summary, raw)
VALUES (?, ?, ?, ?, ?)`,
			batchID, c.ClusterNumber, c.Title, c.ShortSummary, raw); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(`INSERT INTO latest (category, batch_id) VALUES (?, ?)
ON CONFLICT(category) DO UPDATE SET batch_id = excluded.batch_id`,
		category, batchID); err != nil {
		return 0, err
	}
	return batchID, tx.Commit()
}

// LatestBatchID returns the id of the latest stored batch for a category,
// or 0 when nothing is stored yet.
func (s *Store) LatestBatchID(category string) (int64, error) {
	var id int64
	err := s.db.QueryRow(`SELECT batch_id FROM latest WHERE category = ?`, category).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return id, err
}

// UntranslatedCluster is a cluster waiting for translation.
type UntranslatedCluster struct {
	ID      int64
	Title   string
	Summary string
}

// maxTranslateAttempts は自動リトライの対象とする翻訳失敗回数の上限。
// これを超えたクラスタは恒久的に失敗する（拒否・英語エコーなど）とみなし、
// 毎時の掃除ループが同じクラスタで止まり続けるのを防ぐ。手動の -backfill
// はカウンタをリセットして全件をもう一度試す
const maxTranslateAttempts = 5

// MarkFailed records one translation failure for a cluster.
func (s *Store) MarkFailed(id int64) error {
	_, err := s.db.Exec(`UPDATE clusters SET attempts = attempts + 1 WHERE id = ?`, id)
	return err
}

// ClearAttempts resets every failure counter. The one-shot backfill uses it
// to retry clusters the automatic retry gave up on. The tension index uses
// the same counter, so it is reset too.
func (s *Store) ClearAttempts() error {
	if _, err := s.db.Exec(`UPDATE clusters SET attempts = 0`); err != nil {
		return err
	}
	_, err := s.db.Exec(`UPDATE chaos SET attempts = 0`)
	return err
}

// UntranslatedClusters lists untranslated clusters of a batch in display order.
func (s *Store) UntranslatedClusters(batchID int64) ([]UntranslatedCluster, error) {
	rows, err := s.db.Query(`
SELECT id, title, summary FROM clusters
WHERE batch_id = ? AND (title_ja IS NULL OR title_ja = '')
AND attempts < ?
ORDER BY cluster_number`, batchID, maxTranslateAttempts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UntranslatedCluster
	for rows.Next() {
		var c UntranslatedCluster
		if err := rows.Scan(&c.ID, &c.Title, &c.Summary); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UntranslatedAll lists every untranslated cluster across all batches,
// excluding the given category files (e.g. categories written in Japanese
// and never translated). Used by the one-shot backfill mode and by the
// catch-up phase of RunRefresh.
func (s *Store) UntranslatedAll(excludeFiles []string) ([]UntranslatedCluster, error) {
	query := `
SELECT c.id, c.title, c.summary FROM clusters c
JOIN batches b ON b.id = c.batch_id
WHERE (c.title_ja IS NULL OR c.title_ja = '')
AND c.attempts < ?`
	args := []any{maxTranslateAttempts}
	if len(excludeFiles) > 0 {
		placeholders := make([]string, len(excludeFiles))
		for i, f := range excludeFiles {
			placeholders[i] = "?"
			args = append(args, f)
		}
		query += " AND b.category NOT IN (" + strings.Join(placeholders, ",") + ")"
	}
	query += " ORDER BY c.id"
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UntranslatedCluster
	for rows.Next() {
		var c UntranslatedCluster
		if err := rows.Scan(&c.ID, &c.Title, &c.Summary); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// MarkTranslated saves the Japanese title and summary for one cluster.
func (s *Store) MarkTranslated(id int64, titleJa, summaryJa string) error {
	_, err := s.db.Exec(`UPDATE clusters
SET title_ja = ?, summary_ja = ?, translated_at = ? WHERE id = ?`,
		titleJa, summaryJa, time.Now().Unix(), id)
	return err
}

// ClusterView is one cluster as served to the UI.
type ClusterView struct {
	ClusterNumber int             `json:"cluster_number"`
	Title         string          `json:"title"`
	TitleJa       string          `json:"title_ja"`
	Summary       string          `json:"summary"`
	SummaryJa     string          `json:"summary_ja"`
	Translated    bool            `json:"translated"`
	Articles      []Article       `json:"articles"`
	Raw           json.RawMessage `json:"-"`
}

// LatestClusters returns the latest batch of a category, ready for the UI.
func (s *Store) LatestClusters(category string) ([]ClusterView, int64, error) {
	var batchID int64
	err := s.db.QueryRow(`SELECT batch_id FROM latest WHERE category = ?`, category).Scan(&batchID)
	if err == sql.ErrNoRows {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Query(`
SELECT cluster_number, title, title_ja, summary, summary_ja, raw
FROM clusters WHERE batch_id = ? ORDER BY cluster_number`, batchID)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []ClusterView
	for rows.Next() {
		var v ClusterView
		var titleJa, summaryJa sql.NullString
		var raw string
		if err := rows.Scan(&v.ClusterNumber, &v.Title, &titleJa, &v.Summary, &summaryJa, &raw); err != nil {
			return nil, 0, err
		}
		v.TitleJa = titleJa.String
		v.SummaryJa = summaryJa.String
		// 空文字の翻訳は翻訳失敗として保存されてしまうことがあるため、
		// 未翻訳（英語表示）として扱う
		v.Translated = titleJa.Valid && summaryJa.Valid && strings.TrimSpace(titleJa.String) != ""
		v.Raw = json.RawMessage(raw)
		var c KagiCluster
		if json.Unmarshal(v.Raw, &c) == nil {
			v.Articles = c.Articles
		}
		out = append(out, v)
	}
	return out, batchID, rows.Err()
}

// PendingCount returns the number of untranslated clusters per category for
// status reporting.
func (s *Store) PendingCount(category string) (int, error) {
	var n int
	err := s.db.QueryRow(`
SELECT COUNT(*) FROM clusters c
JOIN latest l ON l.batch_id = c.batch_id
WHERE l.category = ? AND (c.title_ja IS NULL OR c.title_ja = '')
AND c.attempts < ?`, category, maxTranslateAttempts).Scan(&n)
	return n, err
}

// ChaosDriverView is one driver story as served to the UI.
type ChaosDriverView struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// ChaosView is the World Tension Index as served to the UI.
type ChaosView struct {
	Score         int               `json:"score"`
	Description   string            `json:"description"`
	DescriptionJa string            `json:"description_ja"`
	Translated    bool              `json:"translated"`
	LastUpdated   string            `json:"last_updated"`
	Drivers       []ChaosDriverView `json:"drivers"`
}

// SaveChaos stores the latest tension index. LastUpdated is the freshness
// marker: an unchanged value is a no-op, a changed value replaces the row and
// resets the Japanese translation (the description text has changed, so a
// kept translation would describe the wrong day). Returns whether a new
// value was stored.
func (s *Store) SaveChaos(c *ChaosIndex) (bool, error) {
	drivers, err := json.Marshal(c.Drivers)
	if err != nil {
		return false, err
	}
	if len(c.Drivers) == 0 { // nil slice marshals to "null"
		drivers = []byte("[]")
	}
	res, err := s.db.Exec(`
INSERT INTO chaos (id, score, description, last_updated, drivers, fetched_at)
VALUES (1, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  score        = excluded.score,
  description  = excluded.description,
  last_updated = excluded.last_updated,
  drivers      = excluded.drivers,
  fetched_at   = excluded.fetched_at,
  description_ja = NULL,
  attempts     = 0
WHERE excluded.last_updated <> chaos.last_updated`,
		c.Score, c.Description, c.LastUpdated, string(drivers), time.Now().Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// absolutizeKagiURL turns the relative driver paths of the chaos payload into
// absolute links to the original Kagi News pages.
func absolutizeKagiURL(u string) string {
	if u == "" || strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		return u
	}
	return "https://news.kagi.com" + u
}

// LatestChaos returns the stored tension index, or nil when nothing is
// stored yet.
func (s *Store) LatestChaos() (*ChaosView, error) {
	row := s.db.QueryRow(`
SELECT score, description, description_ja, last_updated, drivers
FROM chaos WHERE id = 1`)
	var v ChaosView
	var descJa sql.NullString
	var drivers string
	if err := row.Scan(&v.Score, &v.Description, &descJa, &v.LastUpdated, &drivers); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	v.DescriptionJa = descJa.String
	// 空文字の翻訳は失敗として扱う（クラスタと同じ規律）
	v.Translated = descJa.Valid && strings.TrimSpace(descJa.String) != ""
	var ds []ChaosDriver
	if json.Unmarshal([]byte(drivers), &ds) == nil {
		for _, d := range ds {
			v.Drivers = append(v.Drivers, ChaosDriverView{Title: d.Title, URL: absolutizeKagiURL(d.URL)})
		}
	}
	return &v, nil
}

// PendingChaos is the stored tension index description waiting for a Japanese
// translation.
type PendingChaos struct {
	ID          int64
	Description string
}

// UntranslatedChaos returns the pending tension index description, or nil
// when it is translated or the retry budget (same counter as the clusters)
// is spent.
func (s *Store) UntranslatedChaos() (*PendingChaos, error) {
	row := s.db.QueryRow(`
SELECT id, description FROM chaos WHERE id = 1
AND (description_ja IS NULL OR description_ja = '') AND attempts < ?`,
		maxTranslateAttempts)
	var p PendingChaos
	if err := row.Scan(&p.ID, &p.Description); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return &p, nil
}

// MarkChaosTranslated saves the Japanese description.
func (s *Store) MarkChaosTranslated(descJa string) error {
	_, err := s.db.Exec(`UPDATE chaos SET description_ja = ? WHERE id = 1`, descJa)
	return err
}

// MarkChaosFailed counts one failed translation attempt.
func (s *Store) MarkChaosFailed() error {
	_, err := s.db.Exec(`UPDATE chaos SET attempts = attempts + 1 WHERE id = 1`)
	return err
}

// ReadState is the shared read-mark state of one category. Read holds the
// cluster numbers of the batch identified by BatchTs. Cluster numbers only
// make sense within one batch, so they are always stored with BatchTs.
type ReadState struct {
	BatchTs int64 `json:"batch_ts"`
	Read    []int `json:"read"`
}

// parseReadNumbers decodes the JSON array stored in read_state.numbers.
func parseReadNumbers(raw string) ([]int, error) {
	if raw == "" {
		return []int{}, nil
	}
	var nums []int
	if err := json.Unmarshal([]byte(raw), &nums); err != nil {
		return nil, fmt.Errorf("parse read numbers: %w", err)
	}
	if nums == nil {
		nums = []int{}
	}
	return nums, nil
}

// GetReadState returns the stored read state of a category. A category with
// no stored state yet yields {BatchTs: 0, Read: []}.
func (s *Store) GetReadState(category string) (*ReadState, error) {
	var batchTs int64
	var raw string
	err := s.db.QueryRow(`SELECT batch_ts, numbers FROM read_state WHERE category = ?`, category).
		Scan(&batchTs, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return &ReadState{BatchTs: 0, Read: []int{}}, nil
	}
	if err != nil {
		return nil, err
	}
	nums, err := parseReadNumbers(raw)
	if err != nil {
		return nil, err
	}
	return &ReadState{BatchTs: batchTs, Read: nums}, nil
}

// MergeReadState merges client-side read marks into the stored state and
// returns the merged result. Same batch: union, so one device never erases
// another device's marks. A newer batch replaces the stored one, because the
// old batch's cluster numbers are meaningless afterwards. An older batch is
// ignored and the stored state is returned unchanged.
func (s *Store) MergeReadState(category string, batchTs int64, numbers []int) (*ReadState, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var curTs int64
	var curRaw string
	err = tx.QueryRow(`SELECT batch_ts, numbers FROM read_state WHERE category = ?`, category).
		Scan(&curTs, &curRaw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// no stored state: the incoming state is the whole truth
	case err != nil:
		return nil, err
	case batchTs < curTs:
		// stale client: keep the stored state as is
		nums, err := parseReadNumbers(curRaw)
		if err != nil {
			return nil, err
		}
		return &ReadState{BatchTs: curTs, Read: nums}, nil
	case batchTs == curTs:
		// same batch: union both sets
		curNums, err := parseReadNumbers(curRaw)
		if err != nil {
			return nil, err
		}
		seen := make(map[int]bool, len(curNums)+len(numbers))
		for _, n := range curNums {
			seen[n] = true
		}
		for _, n := range numbers {
			if !seen[n] {
				curNums = append(curNums, n)
				seen[n] = true
			}
		}
		numbers = curNums
	default:
		// newer batch: old numbers are meaningless, incoming wins
	}
	if numbers == nil {
		numbers = []int{}
	}
	raw, err := json.Marshal(numbers)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`
INSERT INTO read_state (category, batch_ts, numbers) VALUES (?, ?, ?)
ON CONFLICT(category) DO UPDATE SET batch_ts = excluded.batch_ts, numbers = excluded.numbers`,
		category, batchTs, string(raw)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &ReadState{BatchTs: batchTs, Read: numbers}, nil
}
