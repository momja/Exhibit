package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Agent conversations kept with the artifact they worked on (migration 033).
//
// A conversation is stored as Pi writes it: its session file, which is also
// the one format `pi --session` starts from, so keeping it is what makes a
// conversation resumable and nothing else is needed for that. It is stored in
// the row that already existed for the conversation, beside two facts about it
// — which version of the artifact it was last working against, and what it was
// about — because those are what a person needs to pick one from a list.

// Transcript is one agent conversation.
type Transcript struct {
	ArtifactID string `json:"-"`
	SessionID  string `json:"session_id"`
	// Title is the conversation's first prompt, shortened.
	Title string `json:"title"`
	// VersionSeq is the artifact's head version when the conversation last
	// settled: the code and saved data it was last working against. 0 means
	// unknown, which only conversations kept before migration 033 are.
	VersionSeq int `json:"version_seq"`
	// Resumable reports whether a session can be started from it. Only a
	// conversation kept with a session file can; an older one holds a dump of
	// Pi's messages, which can be read and nothing more.
	Resumable bool      `json:"resumable"`
	UpdatedAt time.Time `json:"updated_at"`
	// StatePrivate is the conversation's own choice about the artifact's
	// saved data (Exh-uf6a): nil when it made none and follows the artifact's
	// setting. Continuing the conversation keeps it.
	StatePrivate *bool `json:"-"`

	// AttachmentIDs are the inventory IDs from the exact settled prefix saved
	// with SessionFile, supplied by the caller from its trusted Pi session
	// entries. SaveTranscript promotes only these staged rows in the same
	// transaction; unknown, foreign or out-of-session IDs fail the save.
	AttachmentIDs []string `json:"-"`

	// What a conversation is made of, loaded by GetTranscript alone. They are
	// the bulk of a row, and a list has no use for them.
	SessionFile string `json:"-"` // Pi's session file; empty for an older conversation
	Messages    string `json:"-"` // that older conversation's message dump
	// ThemeChoices is a small JSON array of committed theme selections kept
	// beside the session file rather than inside Pi's bytes.
	ThemeChoices string `json:"-"`
}

// SaveTranscript stores a conversation, replacing what was kept of it before.
// It is stamped with the artifact's head version in the same transaction that
// stores the file, so the two cannot disagree about the moment they describe.
// A save with no privacy choice leaves a kept one alone: a choice is never
// withdrawn, and a session that cannot make one, such as the native app's,
// continues the conversation without erasing it.
//
// When AttachmentIDs are supplied, each must name an attachment in this
// owner's artifact and conversation; staged rows among them are promoted to
// saved in the same transaction. Historical tombstones stay unavailable, and
// any missing or foreign ID rolls the whole save back. Ordinary callers that
// supply no IDs and leave the staged inventory untouched.
func (s *SQLiteStore) SaveTranscript(ctx context.Context, ownerID int64, t Transcript) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ownsArtifactTx(ctx, tx, ownerID, t.ArtifactID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO agent_transcripts (artifact_id, session_id, title, session_file, version_seq, state_private, updated_at)
		 VALUES (?, ?, ?, ?, (SELECT MAX(seq) FROM artifact_versions WHERE artifact_id = ?), ?, datetime('now'))
		 ON CONFLICT(artifact_id, session_id) DO UPDATE SET
		     title=excluded.title, session_file=excluded.session_file,
		     version_seq=excluded.version_seq,
		     state_private=COALESCE(excluded.state_private, agent_transcripts.state_private),
		     updated_at=excluded.updated_at`,
		t.ArtifactID, t.SessionID, t.Title, t.SessionFile, t.ArtifactID, t.StatePrivate); err != nil {
		return err
	}
	if err := promoteTranscriptAttachments(ctx, tx, ownerID, t.ArtifactID, t.SessionID, t.AttachmentIDs); err != nil {
		return err
	}
	return tx.Commit()
}

// SetTranscriptThemeChoices records committed theme selections beside a
// conversation, including before its first settled turn exists. A row made
// here is readable in History but has no session file yet, so it cannot be
// resumed from a half-finished Pi session.
func (s *SQLiteStore) SetTranscriptThemeChoices(ctx context.Context, ownerID int64, artifactID, sessionID, title, choices string) error {
	if err := s.ownsArtifact(ctx, ownerID, artifactID); err != nil {
		return err
	}
	if choices == "" {
		choices = "[]"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := setTranscriptThemeChoicesExec(ctx, tx, artifactID, sessionID, title, choices); err != nil {
		return err
	}
	return tx.Commit()
}

func setTranscriptThemeChoicesExec(ctx context.Context, exec sqlExecer, artifactID, sessionID, title, choices string) error {
	_, err := exec.ExecContext(ctx,
		`INSERT INTO agent_transcripts (artifact_id, session_id, title, version_seq)
		 VALUES (?, ?, ?, COALESCE((SELECT MAX(seq) FROM artifact_versions WHERE artifact_id = ?), 0))
		 ON CONFLICT(artifact_id, session_id) DO UPDATE SET
		     title=CASE WHEN agent_transcripts.title = '' THEN excluded.title ELSE agent_transcripts.title END,
		     updated_at=datetime('now')`,
		artifactID, sessionID, title, artifactID)
	if err != nil {
		return err
	}
	_, err = exec.ExecContext(ctx,
		`INSERT INTO agent_transcript_theme_choices (artifact_id, session_id, theme_choices, updated_at)
		 VALUES (?, ?, ?, datetime('now'))
		 ON CONFLICT(artifact_id, session_id) DO UPDATE SET
		     theme_choices=excluded.theme_choices,
		     updated_at=excluded.updated_at`,
		artifactID, sessionID, choices)
	return err
}

// SetTranscriptStatePrivate records a choice the conversation makes between
// saves, so it holds even if the conversation is continued before its next
// turn is kept. A conversation not kept yet has nothing to continue from; its
// first save carries the choice.
func (s *SQLiteStore) SetTranscriptStatePrivate(ctx context.Context, ownerID int64, artifactID, sessionID string, private bool) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE agent_transcripts SET state_private = ?
		  WHERE artifact_id = ? AND session_id = ? AND `+ownedArtifact("agent_transcripts"),
		private, artifactID, sessionID, ownerID)
	return err
}

func listTranscriptsQuery() string {
	return `SELECT session_id, title, version_seq, typeof(session_file) = 'text', updated_at
		   FROM agent_transcripts
		  WHERE artifact_id = ? AND ` + ownedArtifact("agent_transcripts") + `
		  ORDER BY updated_at DESC, session_id`
}

// ListTranscripts returns an artifact's conversations, most recently active
// first. Another owner's artifact reads as having none.
//
// "Has a session file" is asked with typeof() rather than a comparison: SQLite
// answers it from the record header, where a comparison would read every
// stored file just to say whether it is there.
func (s *SQLiteStore) ListTranscripts(ctx context.Context, ownerID int64, artifactID string) ([]Transcript, error) {
	rows, err := s.db.QueryContext(ctx,
		listTranscriptsQuery(),
		artifactID, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Transcript{}
	for rows.Next() {
		t := Transcript{ArtifactID: artifactID}
		var updatedAt any
		if err := rows.Scan(&t.SessionID, &t.Title, &t.VersionSeq, &t.Resumable, &updatedAt); err != nil {
			return nil, err
		}
		t.UpdatedAt = anyToTime(updatedAt)
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetTranscript returns one conversation with its contents, or (nil, nil) when
// it does not exist or the artifact is another owner's.
func (s *SQLiteStore) GetTranscript(ctx context.Context, ownerID int64, artifactID, sessionID string) (*Transcript, error) {
	t := &Transcript{ArtifactID: artifactID, SessionID: sessionID}
	var file sql.NullString
	var private sql.NullBool
	var updatedAt any
	err := s.db.QueryRowContext(ctx,
		`SELECT title, version_seq, session_file, messages,
		        COALESCE((SELECT theme_choices FROM agent_transcript_theme_choices
		                   WHERE artifact_id = agent_transcripts.artifact_id AND session_id = agent_transcripts.session_id), '[]'),
		        state_private, updated_at
		   FROM agent_transcripts
		  WHERE artifact_id = ? AND session_id = ? AND `+ownedArtifact("agent_transcripts"),
		artifactID, sessionID, ownerID).Scan(&t.Title, &t.VersionSeq, &file, &t.Messages, &t.ThemeChoices, &private, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t.SessionFile, t.Resumable = file.String, file.Valid
	if private.Valid {
		t.StatePrivate = &private.Bool
	}
	t.UpdatedAt = anyToTime(updatedAt)
	return t, nil
}
