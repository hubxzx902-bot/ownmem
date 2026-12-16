package verblore

import (
	"database/sql"
	"strings"
)

// Identical passages resolved from multiple sources share their vector.
// The key represents the actual embedding input (including title if used).
func vectorKey(title, chunk string) string {
	if title == "" || strings.HasPrefix(chunk, title) {
		return digest(chunk)
	}
	return digest(title + "\n" + chunk)
}
func initIndex(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`ALTER TABLE parts ADD COLUMN vector_key TEXT NOT NULL DEFAULT '';
 CREATE TABLE IF NOT EXISTS vectors(key TEXT NOT NULL,model TEXT NOT NULL,vec BLOB NOT NULL,PRIMARY KEY(key,model));`); err != nil {
		return err
	}
	var cursor int64
	for {
		type existing struct {
			id         int64
			key, model string
			data       []byte
		}
		rows, err := tx.Query(`SELECT p.id,CASE WHEN p.seq=0 THEN m.title ELSE '' END,p.passage,p.model,p.vec
   FROM parts p JOIN memories m ON m.id=p.memory WHERE p.id>? ORDER BY p.id LIMIT 128`, cursor)
		if err != nil {
			return err
		}
		var pages []existing
		for rows.Next() {
			var title, chunk string
			var row existing
			if err = rows.Scan(&row.id, &title, &chunk, &row.model, &row.data); err != nil {
				rows.Close()
				return err
			}
			cursor = row.id
			row.key = vectorKey(title, chunk)
			pages = append(pages, row)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		if len(pages) == 0 {
			break
		}
		for _, row := range pages {
			if _, err = tx.Exec("UPDATE parts SET vector_key=? WHERE id=?", row.key, row.id); err != nil {
				return err
			}
			if len(row.data) > 0 && row.model != "" {
				if _, err = tx.Exec("INSERT OR IGNORE INTO vectors VALUES(?,?,?)", row.key, row.model, row.data); err != nil {
					return err
				}
			}
		}
	}
	_, err = tx.Exec(`ALTER TABLE parts DROP COLUMN vec;
 ALTER TABLE parts DROP COLUMN model;
 CREATE INDEX IF NOT EXISTS part_key ON parts(vector_key);
 CREATE TRIGGER IF NOT EXISTS clean_vectors AFTER DELETE ON parts BEGIN
   DELETE FROM vectors WHERE key=old.vector_key AND NOT EXISTS(SELECT 1 FROM parts WHERE vector_key=old.vector_key);
 END;
 PRAGMA user_version=4;`)
	if err != nil {
		return err
	}
	return tx.Commit()
}
