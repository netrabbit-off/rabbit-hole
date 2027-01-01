package repositories

import (
	"database/sql"
	"fmt"
)

const schemaVersion = 1

func migrate(db *sql.DB) error {
	var current int
	if err := db.QueryRow("PRAGMA user_version").Scan(&current); err != nil {
		return fmt.Errorf("read user_version: %w", err)
	}

	if current >= schemaVersion {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin migration: %w", err)
	}
	defer tx.Rollback()

	if current < 1 {
		stmts := []string{
			`CREATE TABLE IF NOT EXISTS feedback (
				user_id    TEXT    NOT NULL,
				track_id   TEXT    NOT NULL,
				value      TEXT    NOT NULL CHECK (value IN ('like','dislike')),
				updated_at INTEGER NOT NULL,
				PRIMARY KEY (user_id, track_id)
			) WITHOUT ROWID`,
			`CREATE TABLE IF NOT EXISTS playback (
				id       INTEGER PRIMARY KEY AUTOINCREMENT,
				user_id  TEXT    NOT NULL,
				track_id TEXT    NOT NULL,
				event    TEXT    NOT NULL CHECK (event IN ('play','pause','skip','ended')),
				at       INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_playback_user_track ON playback(user_id, track_id)`,
			`CREATE INDEX IF NOT EXISTS idx_playback_user_at    ON playback(user_id, at)`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return fmt.Errorf("migrate 1: %w", err)
			}
		}
	}

	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return fmt.Errorf("set user_version: %w", err)
	}

	return tx.Commit()
}
