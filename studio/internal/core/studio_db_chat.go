package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"inferyard/internal/store"
	"strings"
	"time"
)

func (d *studioDB) loadChatSessions(ctx context.Context, limit int) ([]ChatSession, error) {
	if d == nil || d.db == nil {
		return nil, store.ErrClosed
	}
	if limit <= 0 {
		limit = maxChatSessions
	}
	rows, err := d.db.Reader.QueryContext(ctx, `
		SELECT session_id, title, target_id, params_json, updated_at
		FROM chat_sessions
		ORDER BY updated_at DESC, session_id ASC
		LIMIT ?;
	`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	sessions := make([]ChatSession, 0, 8)
	for rows.Next() {
		var s ChatSession
		var paramsJSON, updatedStr string
		if err := rows.Scan(&s.ID, &s.Title, &s.TargetID, &paramsJSON, &updatedStr); err != nil {
			return nil, err
		}
		if paramsJSON != "" {
			_ = json.Unmarshal([]byte(paramsJSON), &s.Params)
		}
		s.Params = normalizeChatParams(s.Params)
		if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
			s.UpdatedAt = t
		}
		sessions = append(sessions, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range sessions {
		msgs, err := d.loadChatMessages(ctx, sessions[i].ID)
		if err != nil {
			return nil, err
		}
		for j := range msgs {
			if msgs[j].Status == ChatStatusThinking || msgs[j].Status == ChatStatusStreaming {
				msgs[j].Status = ChatStatusStopped
			}
		}
		sessions[i].Messages = msgs
	}
	return sessions, nil
}

func (d *studioDB) loadChatMessages(ctx context.Context, sessionID string) ([]ChatMessage, error) {
	rows, err := d.db.Reader.QueryContext(ctx, `
		SELECT message_id, role, content, thinking, status, model_label, engine_label, error_text, metrics_json, created_at
		FROM chat_messages
		WHERE session_id = ?
		ORDER BY ord ASC;
	`, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var msgs []ChatMessage
	for rows.Next() {
		var m ChatMessage
		var metricsJSON, createdStr string
		if err := rows.Scan(&m.ID, &m.Role, &m.Content, &m.Thinking, &m.Status, &m.ModelLabel, &m.EngineLabel, &m.ErrorText, &metricsJSON, &createdStr); err != nil {
			return nil, err
		}
		if metricsJSON != "" && metricsJSON != "{}" {
			_ = json.Unmarshal([]byte(metricsJSON), &m.Metrics)
		}
		if t, err := time.Parse(time.RFC3339Nano, createdStr); err == nil {
			m.CreatedAt = t
		}
		msgs = append(msgs, m)
	}
	return msgs, rows.Err()
}

func formatTimeUTC(t time.Time) string {
	if t.IsZero() {
		return time.Now().UTC().Format(time.RFC3339Nano)
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func (d *studioDB) upsertChatSessionMeta(ctx context.Context, sess ChatSession) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	paramsRaw, err := json.Marshal(normalizeChatParams(sess.Params))
	if err != nil {
		return err
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO chat_sessions (session_id, title, target_id, params_json, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(session_id) DO UPDATE SET
				title = excluded.title,
				target_id = excluded.target_id,
				params_json = excluded.params_json,
				updated_at = excluded.updated_at;
		`, sess.ID, sess.Title, sess.TargetID, string(paramsRaw), formatTimeUTC(sess.UpdatedAt))
		if err != nil {
			return err
		}
		return pruneChatSessionsTx(ctx, tx, maxChatSessions)
	})
}

// upsertChatSession atomically writes ONLY this single session's header and its messages
// (never touching the other ~99 sessions in studio.db).
func (d *studioDB) upsertChatSession(ctx context.Context, sess ChatSession) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	paramsRaw, err := json.Marshal(normalizeChatParams(sess.Params))
	if err != nil {
		return err
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := upsertChatSessionTx(ctx, tx, sess, string(paramsRaw)); err != nil {
			return err
		}
		return pruneChatSessionsTx(ctx, tx, maxChatSessions)
	})
}

func upsertChatSessionTx(ctx context.Context, tx *sql.Tx, sess ChatSession, paramsJSON string) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO chat_sessions (session_id, title, target_id, params_json, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			title = excluded.title,
			target_id = excluded.target_id,
			params_json = excluded.params_json,
			updated_at = excluded.updated_at;
	`, sess.ID, sess.Title, sess.TargetID, paramsJSON, formatTimeUTC(sess.UpdatedAt)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE session_id = ?;`, sess.ID); err != nil {
		return err
	}
	for i, m := range sess.Messages {
		metricsRaw, err := json.Marshal(m.Metrics)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO chat_messages (
				session_id, ord, message_id, role, content, thinking, status,
				model_label, engine_label, error_text, metrics_json, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
		`, sess.ID, i, m.ID, m.Role, m.Content, m.Thinking, m.Status,
			m.ModelLabel, m.EngineLabel, m.ErrorText, string(metricsRaw), formatTimeUTC(m.CreatedAt)); err != nil {
			return err
		}
	}
	return nil
}

func pruneChatSessionsTx(ctx context.Context, tx *sql.Tx, maxSessions int) error {
	if maxSessions <= 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
		DELETE FROM chat_sessions
		WHERE session_id NOT IN (
			SELECT session_id FROM chat_sessions
			ORDER BY updated_at DESC, session_id ASC
			LIMIT ?
		);
	`, maxSessions)
	return err
}

func (d *studioDB) importChatSessionsIfAbsent(ctx context.Context, sessions []ChatSession, markerKey string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	ts := now()
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, sess := range sessions {
			if strings.TrimSpace(sess.ID) == "" {
				continue
			}
			var exists int
			if err := tx.QueryRowContext(ctx, `SELECT 1 FROM chat_sessions WHERE session_id = ?;`, sess.ID).Scan(&exists); err == nil {
				continue
			}
			paramsRaw, err := json.Marshal(normalizeChatParams(sess.Params))
			if err != nil {
				continue
			}
			if err := upsertChatSessionTx(ctx, tx, sess, string(paramsRaw)); err != nil {
				return err
			}
		}
		if err := pruneChatSessionsTx(ctx, tx, maxChatSessions); err != nil {
			return err
		}
		if markerKey != "" {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO studio_meta (key, value, updated_at) VALUES (?, '1', ?)
				ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;
			`, markerKey, ts)
			return err
		}
		return nil
	})
}

func (d *studioDB) deleteChatSession(ctx context.Context, sessionID string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM chat_sessions WHERE session_id = ?;`, sessionID)
		return err
	})
}

func (d *studioDB) clearChatSession(ctx context.Context, sessionID string, updatedAt time.Time) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE session_id = ?;`, sessionID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE chat_sessions SET title = '', updated_at = ? WHERE session_id = ?;`, formatTimeUTC(updatedAt), sessionID)
		return err
	})
}
