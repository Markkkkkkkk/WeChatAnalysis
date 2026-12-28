package store

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
)

// RebuildFTSIndex repopulates messages_fts from all messages and completed enrichments.
func (s *Store) RebuildFTSIndex() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM messages_fts`); err != nil {
		return fmt.Errorf("clear messages_fts: %w", err)
	}
	if _, err := tx.Exec(`
INSERT INTO messages_fts (rowid, conversation_id, month, server_id, sender_name, content, asr_text, ocr_text, doc_text)
SELECT
	m.id,
	m.conversation_id,
	m.month,
	m.server_id,
	COALESCE(NULLIF(m.sender_name, ''), mb.name, m.sender_id),
	m.content,
	COALESCE(tasr.result_text, '') || CASE WHEN COALESCE(tvasr.result_text, '') != '' THEN ' ' || tvasr.result_text ELSE '' END,
	TRIM(COALESCE(tocr.result_text, '') || ' ' || COALESCE(tvis.result_text, '') || ' ' || COALESCE(tvvis.result_text, '')),
	COALESCE(tdoc.result_text, '')
FROM messages m
LEFT JOIN members mb ON mb.conversation_id = m.conversation_id AND mb.id = m.sender_id
LEFT JOIN media_tasks tasr ON tasr.media_sha256 = m.media_sha256 AND tasr.task_type = 'asr' AND tasr.status = 'done'
LEFT JOIN media_tasks tvasr ON tvasr.media_sha256 = m.media_sha256 AND tvasr.task_type = 'video_asr' AND tvasr.status = 'done'
LEFT JOIN media_tasks tocr ON tocr.media_sha256 = m.media_sha256 AND tocr.task_type = 'ocr' AND tocr.status = 'done'
LEFT JOIN media_tasks tvis ON tvis.media_sha256 = m.media_sha256 AND tvis.task_type = 'vision' AND tvis.status = 'done'
LEFT JOIN media_tasks tvvis ON tvvis.media_sha256 = m.media_sha256 AND tvvis.task_type = 'video_vision' AND tvvis.status = 'done'
LEFT JOIN media_tasks tdoc ON tdoc.media_sha256 = m.media_sha256 AND tdoc.task_type = 'doc' AND tdoc.status = 'done'
`); err != nil {
		return fmt.Errorf("populate messages_fts: %w", err)
	}
	return tx.Commit()
}

// EnsureFTSPopulated rebuilds messages_fts if messages exist but FTS table is empty.
func (s *Store) EnsureFTSPopulated() error {
	var msgCount, ftsCount int64
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&msgCount); err != nil {
		return err
	}
	if msgCount == 0 {
		return nil
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM messages_fts`).Scan(&ftsCount); err != nil {
		return err
	}
	if ftsCount == 0 {
		return s.RebuildFTSIndex()
	}
	return nil
}

// SyncFTSMessage incrementally updates one message row in messages_fts using O(log N) rowid lookup.
func (s *Store) SyncFTSMessage(convID, serverID string) error {
	var msgID int64
	if err := s.db.QueryRow(`SELECT id FROM messages WHERE conversation_id = ? AND server_id = ?`, convID, serverID).Scan(&msgID); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM messages_fts WHERE rowid = ?`, msgID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
INSERT INTO messages_fts (rowid, conversation_id, month, server_id, sender_name, content, asr_text, ocr_text, doc_text)
SELECT
	m.id,
	m.conversation_id,
	m.month,
	m.server_id,
	COALESCE(NULLIF(m.sender_name, ''), mb.name, m.sender_id),
	m.content,
	COALESCE(tasr.result_text, '') || CASE WHEN COALESCE(tvasr.result_text, '') != '' THEN ' ' || tvasr.result_text ELSE '' END,
	TRIM(COALESCE(tocr.result_text, '') || ' ' || COALESCE(tvis.result_text, '') || ' ' || COALESCE(tvvis.result_text, '')),
	COALESCE(tdoc.result_text, '')
FROM messages m
LEFT JOIN members mb ON mb.conversation_id = m.conversation_id AND mb.id = m.sender_id
LEFT JOIN media_tasks tasr ON tasr.media_sha256 = m.media_sha256 AND tasr.task_type = 'asr' AND tasr.status = 'done'
LEFT JOIN media_tasks tvasr ON tvasr.media_sha256 = m.media_sha256 AND tvasr.task_type = 'video_asr' AND tvasr.status = 'done'
LEFT JOIN media_tasks tocr ON tocr.media_sha256 = m.media_sha256 AND tocr.task_type = 'ocr' AND tocr.status = 'done'
LEFT JOIN media_tasks tvis ON tvis.media_sha256 = m.media_sha256 AND tvis.task_type = 'vision' AND tvis.status = 'done'
LEFT JOIN media_tasks tvvis ON tvvis.media_sha256 = m.media_sha256 AND tvvis.task_type = 'video_vision' AND tvvis.status = 'done'
LEFT JOIN media_tasks tdoc ON tdoc.media_sha256 = m.media_sha256 AND tdoc.task_type = 'doc' AND tdoc.status = 'done'
WHERE m.id = ?
`, msgID); err != nil {
		return err
	}
	return tx.Commit()
}

// SyncFTSByMediaSHA refreshes all FTS entries referencing a media asset whose enrichment just completed.
func (s *Store) SyncFTSByMediaSHA(sha256Hex string) error {
	rows, err := s.db.Query(`SELECT conversation_id, server_id FROM messages WHERE media_sha256 = ?`, sha256Hex)
	if err != nil {
		return err
	}
	type pair struct{ convID, serverID string }
	var pairs []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.convID, &p.serverID); err != nil {
			rows.Close()
			return err
		}
		pairs = append(pairs, p)
	}
	rows.Close()

	for _, p := range pairs {
		if err := s.SyncFTSMessage(p.convID, p.serverID); err != nil {
			return err
		}
	}
	return nil
}

// SearchMessages searches across all conversations and months using FTS5 trigram for 3+ rune queries
// and indexed LIKE fallback for short 1-2 rune CJK/English queries.
func (s *Store) SearchMessages(query, convID, msgType string, limit int) ([]model.EnrichedMessage, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := strings.TrimSpace(query)
	runeCount := utf8.RuneCountInString(q)

	var sb strings.Builder
	var args []any

	sb.WriteString(`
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
`)

	var where []string
	if runeCount >= 3 {
		// Quote query for literal trigram phrase search in FTS5
		ftsQuery := `"` + strings.ReplaceAll(q, `"`, `""`) + `"`
		sb.WriteString(`JOIN messages_fts f ON f.rowid = m.id `)
		where = append(where, `messages_fts MATCH ?`)
		args = append(args, ftsQuery)
	} else if runeCount > 0 {
		like := "%" + q + "%"
		where = append(where, `(
			COALESCE(NULLIF(m.sender_name, ''), mb.name, m.sender_id) LIKE ? OR
			m.content LIKE ? OR
			COALESCE(tasr.result_text, '') LIKE ? OR
			COALESCE(tocr.result_text, '') LIKE ? OR
			COALESCE(tvis.result_text, '') LIKE ? OR
			COALESCE(tdoc.result_text, '') LIKE ? OR
			COALESCE(tvasr.result_text, '') LIKE ? OR
			COALESCE(tvvis.result_text, '') LIKE ?
		)`)
		args = append(args, like, like, like, like, like, like, like, like)
	}

	if convID != "" && convID != "all" {
		where = append(where, `m.conversation_id = ?`)
		args = append(args, convID)
	}
	if msgType != "" && msgType != "all" {
		where = append(where, `m.type = ?`)
		args = append(args, msgType)
	}

	if len(where) > 0 {
		sb.WriteString(" WHERE " + strings.Join(where, " AND "))
	}
	sb.WriteString(" ORDER BY m.timestamp DESC, m.seq DESC LIMIT ?")
	args = append(args, limit)

	rows, err := s.db.Query(sb.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("search messages: %w", err)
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
