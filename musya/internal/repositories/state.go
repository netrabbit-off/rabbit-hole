package repositories

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/netrabbit-off/rabbit-hole/pkg/models"
	_ "modernc.org/sqlite"
)

// StateRepository — персистентное хранилище feedback/playback.
// Не зависит от HTTP и Recommender; только read/write по ключу.
type StateRepository interface {
	LoadAllFeedback() (map[string]map[string]string, error)
	LoadAllPlayback() (map[string]map[string][]models.PlaybackRecord, error)

	SetFeedback(userID, trackID, value string) error
	AddPlayback(userID, trackID, event string, at time.Time) error

	Close() error
}

// ------------------------------------------------------------
// SQLite implementation
// ------------------------------------------------------------

type sqliteStateRepository struct {
	writer              *sql.DB
	reader              *sql.DB
	maxPlaybackPerTrack int
}

func NewSQLiteStateRepository(path string, maxPlaybackPerTrack int) (StateRepository, error) {
	dsn := fmt.Sprintf(
		"file:%s?_journal_mode=WAL&_busy_timeout=5000&_foreign_keys=on&_synchronous=NORMAL",
		path,
	)

	writer, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open writer: %w", err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)

	reader, err := sql.Open("sqlite", dsn)
	if err != nil {
		writer.Close()
		return nil, fmt.Errorf("open reader: %w", err)
	}
	reader.SetMaxOpenConns(8)
	reader.SetMaxIdleConns(8)

	if err := migrate(writer); err != nil {
		writer.Close()
		reader.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}

	return &sqliteStateRepository{
		writer:              writer,
		reader:              reader,
		maxPlaybackPerTrack: maxPlaybackPerTrack,
	}, nil
}

func (r *sqliteStateRepository) LoadAllFeedback() (map[string]map[string]string, error) {
	rows, err := r.reader.Query(`SELECT user_id, track_id, value FROM feedback`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]map[string]string)
	for rows.Next() {
		var userID, trackID, value string
		if err := rows.Scan(&userID, &trackID, &value); err != nil {
			return nil, err
		}
		if out[userID] == nil {
			out[userID] = make(map[string]string)
		}
		out[userID][trackID] = value
	}
	return out, rows.Err()
}

func (r *sqliteStateRepository) LoadAllPlayback() (map[string]map[string][]models.PlaybackRecord, error) {
	rows, err := r.reader.Query(
		`SELECT user_id, track_id, event, at FROM playback ORDER BY at, id`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]map[string][]models.PlaybackRecord)
	for rows.Next() {
		var userID, trackID, event string
		var at int64
		if err := rows.Scan(&userID, &trackID, &event, &at); err != nil {
			return nil, err
		}
		if out[userID] == nil {
			out[userID] = make(map[string][]models.PlaybackRecord)
		}
		out[userID][trackID] = append(out[userID][trackID], models.PlaybackRecord{
			Event: event,
			At:    time.Unix(at, 0).UTC(),
		})
	}
	return out, rows.Err()
}

func (r *sqliteStateRepository) SetFeedback(userID, trackID, value string) error {
	if value == "none" || value == "" {
		_, err := r.writer.Exec(
			`DELETE FROM feedback WHERE user_id = ? AND track_id = ?`,
			userID, trackID,
		)
		return err
	}

	_, err := r.writer.Exec(
		`INSERT INTO feedback (user_id, track_id, value, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(user_id, track_id) DO UPDATE
		 SET value = excluded.value, updated_at = excluded.updated_at`,
		userID, trackID, value, time.Now().Unix(),
	)
	return err
}

func (r *sqliteStateRepository) AddPlayback(userID, trackID, event string, at time.Time) error {
	tx, err := r.writer.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`INSERT INTO playback (user_id, track_id, event, at) VALUES (?, ?, ?, ?)`,
		userID, trackID, event, at.Unix(),
	); err != nil {
		return err
	}

	if r.maxPlaybackPerTrack > 0 {
		if _, err := tx.Exec(
			`DELETE FROM playback
			 WHERE user_id = ? AND track_id = ?
			   AND id NOT IN (
			     SELECT id FROM playback
			     WHERE user_id = ? AND track_id = ?
			     ORDER BY at DESC, id DESC
			     LIMIT ?
			   )`,
			userID, trackID, userID, trackID, r.maxPlaybackPerTrack,
		); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func (r *sqliteStateRepository) Close() error {
	err1 := r.writer.Close()
	err2 := r.reader.Close()
	if err1 != nil {
		return err1
	}
	return err2
}
