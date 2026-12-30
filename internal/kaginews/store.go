package kaginews

import (
	"database/sql"
	"encoding/json"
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
// to retry clusters the automatic retry gave up on.
func (s *Store) ClearAttempts() error {
	_, err := s.db.Exec(`UPDATE clusters SET attempts = 0`)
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
