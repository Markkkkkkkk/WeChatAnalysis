package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/config"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
)

type Store struct {
	db *sql.DB
}

func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("create db dir: %w", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	// Single open connection avoids SQLITE_BUSY under concurrent writes.
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA cache_size=-64000;",
		"PRAGMA temp_store=MEMORY;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			db.Close()
			return nil, fmt.Errorf("apply pragma %q: %w", p, err)
		}
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS conversations (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'private',
	platform TEXT NOT NULL DEFAULT 'wechat',
	last_msg_ts INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS members (
	conversation_id TEXT NOT NULL,
	id TEXT NOT NULL,
	name TEXT NOT NULL,
	is_self INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (conversation_id, id),
	FOREIGN KEY (conversation_id) REFERENCES conversations(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS media_assets (
	sha256 TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	ext TEXT NOT NULL,
	rel_path TEXT NOT NULL,
	size_bytes INTEGER NOT NULL DEFAULT 0,
	orig_name TEXT NOT NULL DEFAULT '',
	duration_sec INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	conversation_id TEXT NOT NULL,
	server_id TEXT NOT NULL,
	seq INTEGER NOT NULL DEFAULT 0,
	timestamp INTEGER NOT NULL,
	month TEXT NOT NULL,
	sender_id TEXT NOT NULL,
	sender_name TEXT NOT NULL DEFAULT '',
	type TEXT NOT NULL,
	content TEXT NOT NULL DEFAULT '',
	media_sha256 TEXT NOT NULL DEFAULT '',
	media_duration_sec INTEGER NOT NULL DEFAULT 0,
	reply_to_id TEXT NOT NULL DEFAULT '',
	source_device TEXT NOT NULL DEFAULT '',
	raw_json TEXT NOT NULL DEFAULT '',
	UNIQUE (conversation_id, server_id),
	FOREIGN KEY (conversation_id) REFERENCES conversations(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_messages_conv_month_ts ON messages(conversation_id, month, timestamp, seq);
CREATE INDEX IF NOT EXISTS idx_messages_media_sha ON messages(media_sha256);

CREATE TABLE IF NOT EXISTS media_tasks (
	media_sha256 TEXT NOT NULL,
	task_type TEXT NOT NULL,
	provider TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'pending',
	result_text TEXT NOT NULL DEFAULT '',
	result_json TEXT NOT NULL DEFAULT '',
	error_msg TEXT NOT NULL DEFAULT '',
	attempts INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (media_sha256, task_type),
	FOREIGN KEY (media_sha256) REFERENCES media_assets(sha256) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_media_tasks_status ON media_tasks(status, task_type);

CREATE TABLE IF NOT EXISTS sync_runs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	source_device TEXT NOT NULL,
	adapter TEXT NOT NULL,
	input_path TEXT NOT NULL,
	inserted INTEGER NOT NULL DEFAULT 0,
	updated INTEGER NOT NULL DEFAULT 0,
	skipped INTEGER NOT NULL DEFAULT 0,
	media_added INTEGER NOT NULL DEFAULT 0,
	media_deduped INTEGER NOT NULL DEFAULT 0,
	started_at INTEGER NOT NULL,
	finished_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS render_state (
	target TEXT NOT NULL,
	conversation_id TEXT NOT NULL,
	month TEXT NOT NULL,
	content_hash TEXT NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (target, conversation_id, month)
);

CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
	conversation_id UNINDEXED,
	month UNINDEXED,
	server_id UNINDEXED,
	sender_name,
	content,
	asr_text,
	ocr_text,
	doc_text,
	tokenize='trigram'
);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}
	return nil
}

func (s *Store) UpsertConversation(conv model.Conversation) error {
	if conv.Kind == "" {
		conv.Kind = "private"
	}
	if conv.Platform == "" {
		conv.Platform = "wechat"
	}
	now := time.Now().Unix()
	_, err := s.db.Exec(`
INSERT INTO conversations (id, name, kind, platform, last_msg_ts, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	name = CASE WHEN excluded.name != '' THEN excluded.name ELSE conversations.name END,
	kind = CASE WHEN excluded.kind != '' THEN excluded.kind ELSE conversations.kind END,
	last_msg_ts = MAX(conversations.last_msg_ts, excluded.last_msg_ts),
	updated_at = excluded.updated_at
`, conv.ID, conv.Name, conv.Kind, conv.Platform, conv.LastMsgTS, now)
	return err
}

func (s *Store) UpsertMembers(members []model.Member) error {
	if len(members) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(`
INSERT INTO members (conversation_id, id, name, is_self)
VALUES (?, ?, ?, ?)
ON CONFLICT(conversation_id, id) DO UPDATE SET
	name = CASE WHEN excluded.name != '' THEN excluded.name ELSE members.name END,
	is_self = MAX(members.is_self, excluded.is_self)
`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, m := range members {
		isSelf := 0
		if m.IsSelf {
			isSelf = 1
		}
		if _, err := stmt.Exec(m.ConversationID, m.ID, m.Name, isSelf); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) RegisterMediaAsset(asset *model.MediaAsset) error {
	_, err := s.db.Exec(`
INSERT INTO media_assets (sha256, kind, ext, rel_path, size_bytes, orig_name, duration_sec, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(sha256) DO UPDATE SET
	orig_name = CASE WHEN media_assets.orig_name = '' THEN excluded.orig_name ELSE media_assets.orig_name END,
	duration_sec = MAX(media_assets.duration_sec, excluded.duration_sec)
`, asset.SHA256, asset.Kind, asset.Ext, asset.RelPath, asset.SizeBytes, asset.OrigName, asset.DurationSec, asset.CreatedAt)
	return err
}

func (s *Store) EnsureMediaTask(sha256Hex, taskType string) error {
	now := time.Now().Unix()
	_, err := s.db.Exec(`
INSERT INTO media_tasks (media_sha256, task_type, status, updated_at)
VALUES (?, ?, 'pending', ?)
ON CONFLICT(media_sha256, task_type) DO NOTHING
`, sha256Hex, taskType, now)
	return err
}

// RegisterMediaAndTasksBatch inserts/updates media assets and queues media tasks in a single transaction.
func (s *Store) RegisterMediaAndTasksBatch(ctx context.Context, assets []*model.MediaAsset, tasks [][2]string) error {
	if len(assets) == 0 && len(tasks) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if len(assets) > 0 {
		assetStmt, err := tx.PrepareContext(ctx, `
INSERT INTO media_assets (sha256, kind, ext, rel_path, size_bytes, orig_name, duration_sec, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(sha256) DO UPDATE SET
	orig_name = CASE WHEN media_assets.orig_name = '' THEN excluded.orig_name ELSE media_assets.orig_name END,
	duration_sec = MAX(media_assets.duration_sec, excluded.duration_sec)
`)
		if err != nil {
			return err
		}
		defer assetStmt.Close()
		for _, asset := range assets {
			if _, err := assetStmt.ExecContext(ctx,
				asset.SHA256, asset.Kind, asset.Ext, asset.RelPath,
				asset.SizeBytes, asset.OrigName, asset.DurationSec, asset.CreatedAt,
			); err != nil {
				return err
			}
		}
	}

	if len(tasks) > 0 {
		now := time.Now().Unix()
		taskStmt, err := tx.PrepareContext(ctx, `
INSERT INTO media_tasks (media_sha256, task_type, status, updated_at)
VALUES (?, ?, 'pending', ?)
ON CONFLICT(media_sha256, task_type) DO NOTHING
`)
		if err != nil {
			return err
		}
		defer taskStmt.Close()
		for _, t := range tasks {
			if _, err := taskStmt.ExecContext(ctx, t[0], t[1], now); err != nil {
				return err
			}
		}
	}

	return tx.Commit()
}

// UpsertMessagesBatch inserts or merges a batch of messages inside one transaction and syncs FTS.
// When merging duplicate (conversation_id, server_id) across devices, richer non-empty fields are preserved.
func (s *Store) UpsertMessagesBatch(ctx context.Context, msgs []model.Message) (inserted, updated, skipped int64, err error) {
	return s.UpsertMessagesBatchOpts(ctx, msgs, true)
}

// UpsertMessagesBatchOpts inserts or merges a batch of messages inside one transaction.
// Set syncFTS=false during bulk imports and call RebuildFTSIndex once after import finishes.
func (s *Store) UpsertMessagesBatchOpts(ctx context.Context, msgs []model.Message, syncFTS bool) (inserted, updated, skipped int64, err error) {
	if len(msgs) == 0 {
		return 0, 0, 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	defer tx.Rollback()

	checkStmt, err := tx.PrepareContext(ctx, `
SELECT content, media_sha256, sender_name, media_duration_sec, reply_to_id
FROM messages WHERE conversation_id = ? AND server_id = ?
`)
	if err != nil {
		return 0, 0, 0, err
	}
	defer checkStmt.Close()

	insertStmt, err := tx.PrepareContext(ctx, `
INSERT INTO messages (
	conversation_id, server_id, seq, timestamp, month,
	sender_id, sender_name, type, content, media_sha256,
	media_duration_sec, reply_to_id, source_device, raw_json
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`)
	if err != nil {
		return 0, 0, 0, err
	}
	defer insertStmt.Close()

	updateStmt, err := tx.PrepareContext(ctx, `
UPDATE messages SET
	sender_name = CASE WHEN sender_name = '' THEN ? ELSE sender_name END,
	content = CASE WHEN length(?) > length(content) THEN ? ELSE content END,
	media_sha256 = CASE WHEN media_sha256 = '' THEN ? ELSE media_sha256 END,
	media_duration_sec = MAX(media_duration_sec, ?),
	reply_to_id = CASE WHEN reply_to_id = '' THEN ? ELSE reply_to_id END
WHERE conversation_id = ? AND server_id = ?
`)
	if err != nil {
		return 0, 0, 0, err
	}
	defer updateStmt.Close()

	maxTSByConv := make(map[string]int64)

	for _, m := range msgs {
		month := time.Unix(m.Timestamp, 0).Format("2006-01")
		if m.Timestamp > maxTSByConv[m.ConversationID] {
			maxTSByConv[m.ConversationID] = m.Timestamp
		}

		var exContent, exMedia, exSenderName, exReply string
		var exDur int
		scanErr := checkStmt.QueryRowContext(ctx, m.ConversationID, m.ServerID).Scan(
			&exContent, &exMedia, &exSenderName, &exDur, &exReply,
		)
		if scanErr == sql.ErrNoRows {
			if _, err := insertStmt.ExecContext(ctx,
				m.ConversationID, m.ServerID, m.Seq, m.Timestamp, month,
				m.SenderID, m.SenderName, m.Type, m.Content, m.MediaSHA256,
				m.MediaDurationSec, m.ReplyToID, m.SourceDevice, m.RawJSON,
			); err != nil {
				return 0, 0, 0, fmt.Errorf("insert msg %s: %w", m.ServerID, err)
			}
			inserted++
			continue
		}
		if scanErr != nil {
			return 0, 0, 0, scanErr
		}

		// Check if incoming record enriches existing record
		needsUpdate := (exSenderName == "" && m.SenderName != "") ||
			(len(m.Content) > len(exContent)) ||
			(exMedia == "" && m.MediaSHA256 != "") ||
			(m.MediaDurationSec > exDur) ||
			(exReply == "" && m.ReplyToID != "")

		if needsUpdate {
			if _, err := updateStmt.ExecContext(ctx,
				m.SenderName, m.Content, m.Content, m.MediaSHA256,
				m.MediaDurationSec, m.ReplyToID, m.ConversationID, m.ServerID,
			); err != nil {
				return 0, 0, 0, fmt.Errorf("merge msg %s: %w", m.ServerID, err)
			}
			updated++
		} else {
			skipped++
		}
	}

	now := time.Now().Unix()
	for convID, maxTS := range maxTSByConv {
		if _, err := tx.ExecContext(ctx, `
UPDATE conversations
SET last_msg_ts = MAX(last_msg_ts, ?), updated_at = ?
WHERE id = ?
`, maxTS, now, convID); err != nil {
			return 0, 0, 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, 0, err
	}
	// Keep FTS index incrementally synced when requested (disabled during bulk import).
	if syncFTS && (inserted > 0 || updated > 0) {
		for _, m := range msgs {
			_ = s.SyncFTSMessage(m.ConversationID, m.ServerID)
		}
	}
	return inserted, updated, skipped, nil
}

// ResetStaleRunningTasks recovers any tasks left in 'running' state after a crash.
func (s *Store) ResetStaleRunningTasks() (int64, error) {
	res, err := s.db.Exec(`
UPDATE media_tasks SET status = 'pending', updated_at = ?
WHERE status = 'running'
`, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) ListPendingTasks(taskTypes []string, retryFailed bool, maxAttempts, limit int) ([]model.MediaTask, error) {
	statuses := []string{"'pending'"}
	if retryFailed {
		statuses = append(statuses, "'failed'")
	}
	var args []any
	query := fmt.Sprintf(`
SELECT t.media_sha256, t.task_type, t.provider, t.status, t.result_text, t.result_json, t.error_msg, t.attempts, t.updated_at,
       a.rel_path, a.orig_name, a.kind, a.ext, a.size_bytes
FROM media_tasks t
JOIN media_assets a ON a.sha256 = t.media_sha256
WHERE t.status IN (%s) AND t.attempts < ?
`, strings.Join(statuses, ","))
	args = append(args, maxAttempts)

	if len(taskTypes) > 0 {
		placeholders := make([]string, len(taskTypes))
		for i, tt := range taskTypes {
			placeholders[i] = "?"
			args = append(args, tt)
		}
		query += fmt.Sprintf(" AND t.task_type IN (%s)", strings.Join(placeholders, ","))
	}

	query += " ORDER BY t.task_type ASC, t.updated_at ASC, t.media_sha256 ASC"
	if limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", limit)
	}

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tasks []model.MediaTask
	for rows.Next() {
		var t model.MediaTask
		if err := rows.Scan(
			&t.MediaSHA256, &t.TaskType, &t.Provider, &t.Status, &t.ResultText, &t.ResultJSON,
			&t.ErrorMsg, &t.Attempts, &t.UpdatedAt,
			&t.MediaRelPath, &t.MediaOrigName, &t.MediaKind, &t.MediaExt, &t.MediaSize,
		); err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

func (s *Store) MarkTaskRunning(sha256Hex, taskType, provider string) error {
	_, err := s.db.Exec(`
UPDATE media_tasks
SET status = 'running', provider = ?, attempts = attempts + 1, updated_at = ?
WHERE media_sha256 = ? AND task_type = ?
`, provider, time.Now().Unix(), sha256Hex, taskType)
	return err
}

func (s *Store) CompleteTask(sha256Hex, taskType, provider, resultText, resultJSON string) error {
	_, err := s.db.Exec(`
UPDATE media_tasks
SET status = 'done', provider = ?, result_text = ?, result_json = ?, error_msg = '', updated_at = ?
WHERE media_sha256 = ? AND task_type = ?
`, provider, resultText, resultJSON, time.Now().Unix(), sha256Hex, taskType)
	if err != nil {
		return err
	}
	_ = s.SyncFTSByMediaSHA(sha256Hex)
	return nil
}

func (s *Store) FailTask(sha256Hex, taskType, provider, errMsg string) error {
	_, err := s.db.Exec(`
UPDATE media_tasks
SET status = 'failed', provider = ?, error_msg = ?, updated_at = ?
WHERE media_sha256 = ? AND task_type = ?
`, provider, errMsg, time.Now().Unix(), sha256Hex, taskType)
	return err
}

func (s *Store) RecordSyncRun(run model.SyncRun) error {
	_, err := s.db.Exec(`
INSERT INTO sync_runs (
	source_device, adapter, input_path,
	inserted, updated, skipped, media_added, media_deduped,
	started_at, finished_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, run.SourceDevice, run.Adapter, run.InputPath,
		run.Inserted, run.Updated, run.Skipped, run.MediaAdded, run.MediaDeduped,
		run.StartedAt, run.FinishedAt)
	return err
}

func (s *Store) ListConversations() ([]model.Conversation, error) {
	rows, err := s.db.Query(`
SELECT c.id, c.name, c.kind, c.platform, c.last_msg_ts, COUNT(m.id)
FROM conversations c
LEFT JOIN messages m ON m.conversation_id = c.id
GROUP BY c.id
ORDER BY c.last_msg_ts DESC, c.id ASC
`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var convs []model.Conversation
	for rows.Next() {
		var c model.Conversation
		if err := rows.Scan(&c.ID, &c.Name, &c.Kind, &c.Platform, &c.LastMsgTS, &c.MessageCount); err != nil {
			return nil, err
		}
		convs = append(convs, c)
	}
	return convs, rows.Err()
}

func (s *Store) GetConversation(id string) (*model.Conversation, error) {
	var c model.Conversation
	err := s.db.QueryRow(`
SELECT c.id, c.name, c.kind, c.platform, c.last_msg_ts,
       (SELECT COUNT(*) FROM messages WHERE conversation_id = c.id)
FROM conversations c WHERE c.id = ?
`, id).Scan(&c.ID, &c.Name, &c.Kind, &c.Platform, &c.LastMsgTS, &c.MessageCount)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *Store) ListConversationMonths(convID string) ([]string, error) {
	rows, err := s.db.Query(`
SELECT DISTINCT month FROM messages
WHERE conversation_id = ?
ORDER BY month ASC
`, convID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var months []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		months = append(months, m)
	}
	return months, rows.Err()
}

func (s *Store) QueryMessagesByMonth(convID, month string) ([]model.EnrichedMessage, error) {
	rows, err := s.db.Query(`
SELECT
	m.conversation_id, m.server_id, m.seq, m.timestamp,
	m.sender_id,
	COALESCE(NULLIF(m.sender_name, ''), mb.name, m.sender_id),
	COALESCE(mb.is_self, 0),
	m.type, m.content, m.media_sha256,
	COALESCE(a.rel_path, ''), COALESCE(a.orig_name, ''), COALESCE(a.size_bytes, 0),
	MAX(m.media_duration_sec, COALESCE(a.duration_sec, 0)),
	m.reply_to_id, m.source_device,
	COALESCE(tasr.result_text, ''),
	COALESCE(tocr.result_text, ''),
	COALESCE(tvis.result_text, ''),
	COALESCE(tdoc.result_text, ''),
	COALESCE(tvasr.result_text, ''),
	COALESCE(tvvis.result_text, '')
FROM messages m
LEFT JOIN members mb ON mb.conversation_id = m.conversation_id AND mb.id = m.sender_id
LEFT JOIN media_assets a ON a.sha256 = m.media_sha256 AND m.media_sha256 != ''
LEFT JOIN media_tasks tasr ON tasr.media_sha256 = m.media_sha256 AND tasr.task_type = 'asr' AND tasr.status = 'done'
LEFT JOIN media_tasks tocr ON tocr.media_sha256 = m.media_sha256 AND tocr.task_type = 'ocr' AND tocr.status = 'done'
LEFT JOIN media_tasks tvis ON tvis.media_sha256 = m.media_sha256 AND tvis.task_type = 'vision' AND tvis.status = 'done'
LEFT JOIN media_tasks tdoc ON tdoc.media_sha256 = m.media_sha256 AND tdoc.task_type = 'doc' AND tdoc.status = 'done'
LEFT JOIN media_tasks tvasr ON tvasr.media_sha256 = m.media_sha256 AND tvasr.task_type = 'video_asr' AND tvasr.status = 'done'
LEFT JOIN media_tasks tvvis ON tvvis.media_sha256 = m.media_sha256 AND tvvis.task_type = 'video_vision' AND tvvis.status = 'done'
WHERE m.conversation_id = ? AND m.month = ?
ORDER BY m.timestamp ASC, m.seq ASC, m.id ASC
`, convID, month)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.EnrichedMessage
	for rows.Next() {
		var em model.EnrichedMessage
		var isSelf int
		if err := rows.Scan(
			&em.ConversationID, &em.ServerID, &em.Seq, &em.Timestamp,
			&em.SenderID, &em.SenderName, &isSelf,
			&em.Type, &em.Content, &em.MediaSHA256,
			&em.MediaRelPath, &em.MediaOrigName, &em.MediaSizeBytes,
			&em.MediaDurationSec, &em.ReplyToID, &em.SourceDevice,
			&em.ASRText, &em.OCRText, &em.VisionText, &em.DocText, &em.VideoASRText, &em.VideoVisionText,
		); err != nil {
			return nil, err
		}
		em.IsSelf = isSelf == 1
		out = append(out, em)
	}
	return out, rows.Err()
}

// GetMonthContentHash computes a deterministic digest of all messages and done enrichments in a month.
func (s *Store) GetMonthContentHash(convID, month string) (string, error) {
	msgs, err := s.QueryMessagesByMonth(convID, month)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, m := range msgs {
		fmt.Fprintf(h, "%s|%d|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s\n",
			m.ServerID, m.Timestamp, m.SenderID, m.Type, m.Content,
			m.MediaSHA256, m.ASRText, m.OCRText, m.VisionText, m.DocText, m.VideoASRText, m.VideoVisionText)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// GetMediaContext retrieves surrounding chat messages (+/-2 within +/-15 min) and any existing
// video_asr or short_ocr hints for a media asset to ground visual understanding in conversation context.
func (s *Store) GetMediaContext(sha256Hex string) (contextStr string, ocrHint string, msgType string) {
	var convID string
	var ts int64
	var mType string
	err := s.db.QueryRow(`
SELECT conversation_id, timestamp, type
FROM messages
WHERE media_sha256 = ?
ORDER BY timestamp ASC, id ASC
LIMIT 1
`, sha256Hex).Scan(&convID, &ts, &mType)
	if err != nil {
		return "", "", ""
	}
	msgType = mType

	var parts []string
	// Neighboring text/ASR messages within +/-15 minutes
	rows, err := s.db.Query(`
SELECT COALESCE(NULLIF(m.sender_name, ''), mb.name, m.sender_id),
       m.type, m.content, COALESCE(tasr.result_text, '')
FROM messages m
LEFT JOIN members mb ON mb.conversation_id = m.conversation_id AND mb.id = m.sender_id
LEFT JOIN media_tasks tasr ON tasr.media_sha256 = m.media_sha256 AND tasr.task_type = 'asr' AND tasr.status = 'done'
WHERE m.conversation_id = ?
  AND m.timestamp BETWEEN ? AND ?
  AND m.media_sha256 != ?
  AND (m.type IN ('text', 'quote') OR COALESCE(tasr.result_text, '') != '')
ORDER BY ABS(m.timestamp - ?) ASC
LIMIT 4
`, convID, ts-900, ts+900, sha256Hex, ts)
	if err == nil {
		for rows.Next() {
			var sender, t, content, asr string
			if rows.Scan(&sender, &t, &content, &asr) == nil {
				body := strings.TrimSpace(content)
				if asr != "" {
					body = asr
				}
				body = strings.ReplaceAll(body, "\n", " ")
				runes := []rune(body)
				if len(runes) > 50 {
					body = string(runes[:50]) + "…"
				}
				if body != "" {
					parts = append(parts, sender+": "+body)
				}
			}
		}
		rows.Close()
	}

	// Include existing video_asr transcript if this is a video
	var vidASR string
	if s.db.QueryRow(`SELECT result_text FROM media_tasks WHERE media_sha256 = ? AND task_type = 'video_asr' AND status = 'done'`, sha256Hex).Scan(&vidASR) == nil {
		vidASR = strings.TrimSpace(vidASR)
		if vidASR != "" && vidASR != "(无音轨视频)" {
			r := []rune(vidASR)
			if len(r) > 90 {
				vidASR = string(r[:90]) + "…"
			}
			parts = append(parts, "音轨转写: "+vidASR)
		}
	}

	// Include any short_ocr hint from completed ocr task
	var ocrJSON string
	if s.db.QueryRow(`SELECT result_json FROM media_tasks WHERE media_sha256 = ? AND task_type = 'ocr' AND status = 'done'`, sha256Hex).Scan(&ocrJSON) == nil && ocrJSON != "" {
		var obj struct {
			ShortOCR string `json:"short_ocr"`
		}
		if json.Unmarshal([]byte(ocrJSON), &obj) == nil {
			ocrHint = strings.TrimSpace(obj.ShortOCR)
		}
	}

	contextStr = strings.Join(parts, " | ")
	return contextStr, ocrHint, msgType
}

// BackfillMediaTasks idempotently queues ocr/vision/video_vision tasks for already-imported media
// when new enrich providers are enabled in config after import.
func (s *Store) BackfillMediaTasks(cfg *config.Config) (int64, error) {
	now := time.Now().Unix()
	var added int64

	if cfg.Enrich.OCR.Provider != "" && cfg.Enrich.OCR.Provider != "none" {
		minBytes := cfg.Enrich.OCR.MinImageBytes
		if cfg.Enrich.OCR.Provider == "mock" {
			minBytes = 0
		}
		res, err := s.db.Exec(`
INSERT INTO media_tasks (media_sha256, task_type, status, updated_at)
SELECT DISTINCT m.media_sha256, 'ocr', 'pending', ?
FROM messages m
JOIN media_assets a ON a.sha256 = m.media_sha256
WHERE m.type = 'image' AND m.media_sha256 != '' AND a.size_bytes >= ?
ON CONFLICT(media_sha256, task_type) DO NOTHING
`, now, minBytes)
		if err != nil {
			return added, err
		}
		if n, err := res.RowsAffected(); err == nil {
			added += n
		}
	}

	if cfg.Enrich.Vision.Provider != "" && cfg.Enrich.Vision.Provider != "none" {
		// Stickers go straight to vision
		res, err := s.db.Exec(`
INSERT INTO media_tasks (media_sha256, task_type, status, updated_at)
SELECT DISTINCT m.media_sha256, 'vision', 'pending', ?
FROM messages m
JOIN media_assets a ON a.sha256 = m.media_sha256
WHERE m.type = 'sticker' AND m.media_sha256 != ''
ON CONFLICT(media_sha256, task_type) DO NOTHING
`, now)
		if err != nil {
			return added, err
		}
		if n, err := res.RowsAffected(); err == nil {
			added += n
		}

		// Videos queue video_vision
		res, err = s.db.Exec(`
INSERT INTO media_tasks (media_sha256, task_type, status, updated_at)
SELECT DISTINCT m.media_sha256, 'video_vision', 'pending', ?
FROM messages m
JOIN media_assets a ON a.sha256 = m.media_sha256
WHERE m.type = 'video' AND m.media_sha256 != ''
ON CONFLICT(media_sha256, task_type) DO NOTHING
`, now)
		if err != nil {
			return added, err
		}
		if n, err := res.RowsAffected(); err == nil {
			added += n
		}
	}

	return added, nil
}

func (s *Store) GetRenderState(target, convID, month string) (string, error) {
	var hash string
	err := s.db.QueryRow(`
SELECT content_hash FROM render_state
WHERE target = ? AND conversation_id = ? AND month = ?
`, target, convID, month).Scan(&hash)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return hash, err
}

func (s *Store) SetRenderState(target, convID, month, contentHash string) error {
	_, err := s.db.Exec(`
INSERT INTO render_state (target, conversation_id, month, content_hash, updated_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(target, conversation_id, month) DO UPDATE SET
	content_hash = excluded.content_hash,
	updated_at = excluded.updated_at
`, target, convID, month, contentHash, time.Now().Unix())
	return err
}

func (s *Store) GetStatusSummary() (*model.StatusSummary, error) {
	convs, err := s.ListConversations()
	if err != nil {
		return nil, err
	}
	summary := &model.StatusSummary{
		Conversations: convs,
		TaskCounts:    make(map[string]int64),
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&summary.TotalMessages); err != nil {
		return nil, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM media_assets`).Scan(&summary.TotalMedia, &summary.TotalMediaSize); err != nil {
		return nil, err
	}

	rows, err := s.db.Query(`SELECT status, COUNT(*) FROM media_tasks GROUP BY status`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var status string
		var cnt int64
		if err := rows.Scan(&status, &cnt); err != nil {
			rows.Close()
			return nil, err
		}
		summary.TaskCounts[status] = cnt
	}
	rows.Close()

	runRows, err := s.db.Query(`
SELECT id, source_device, adapter, input_path, inserted, updated, skipped, media_added, media_deduped, started_at, finished_at
FROM sync_runs ORDER BY id DESC LIMIT 10
`)
	if err != nil {
		return nil, err
	}
	defer runRows.Close()
	for runRows.Next() {
		var r model.SyncRun
		if err := runRows.Scan(
			&r.ID, &r.SourceDevice, &r.Adapter, &r.InputPath,
			&r.Inserted, &r.Updated, &r.Skipped, &r.MediaAdded, &r.MediaDeduped,
			&r.StartedAt, &r.FinishedAt,
		); err != nil {
			return nil, err
		}
		summary.RecentRuns = append(summary.RecentRuns, r)
	}
	return summary, runRows.Err()
}
