package verblore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"
)

type Origin struct {
	Channel string `json:"channel,omitempty"`
	Writer  string `json:"writer,omitempty"`
	At      string `json:"at,omitempty"`
	ID      string `json:"id"`
	Title   string `json:"title"`
	Project string `json:"project"`
	Source  string `json:"source"`
	File    string `json:"file"`
	URL     string `json:"url"`
}
type Version struct {
	Hash     string `json:"hash"`
	Title    string `json:"title"`
	Saved    string `json:"saved"`
	Revised  string `json:"revised"`
	HasFile  bool   `json:"hasFile,omitempty"`
	Conflict bool   `json:"conflict"`
}

// Group at the presentation layer. Every source retains its own immutable ID,
// archive state, metadata, raw messages, revision history and deletion marker.
func fingerprint(id string, ms []Message) string {
	if strings.HasPrefix(id, "a_") {
		return id
	}
	var body strings.Builder
	for _, msg := range ms {
		t := strings.TrimSpace(strings.ReplaceAll(msg.Text, "\r\n", "\n"))
		if len(ms) == 1 && utf8.RuneCountInString(t) < 12 {
			return id
		}
		if len(ms) > 1 {
			body.WriteString(msg.Role)
			body.WriteByte(0)
		}
		body.WriteString(t)
		body.WriteByte(0)
	}
	return digest(body.String())
}
func initVersions(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("ALTER TABLE memories ADD COLUMN fingerprint TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	for {
		rows, err := tx.Query("SELECT id,body FROM memories WHERE fingerprint='' LIMIT 100")
		if err != nil {
			return err
		}
		keys := map[string]string{}
		for rows.Next() {
			var id string
			var data []byte
			if err = rows.Scan(&id, &data); err != nil {
				rows.Close()
				return err
			}
			var ms []Message
			if err = json.Unmarshal(data, &ms); err != nil {
				rows.Close()
				return err
			}
			keys[id] = fingerprint(id, ms)
		}
		rows.Close()
		if rows.Err() != nil {
			return rows.Err()
		}
		if len(keys) == 0 {
			break
		}
		for id, k := range keys {
			if _, err = tx.Exec("UPDATE memories SET fingerprint=? WHERE id=?", k, id); err != nil {
				return err
			}
		}
	}
	if _, err = tx.Exec("CREATE INDEX IF NOT EXISTS by_fingerprint ON memories(fingerprint,archived);PRAGMA user_version=3"); err != nil {
		return err
	}
	return tx.Commit()
}
func keepVersion(tx *sql.Tx, id, hash, title, saved string, rev float64, body []byte, conflict bool) (bool, error) {
	r, err := tx.Exec(`INSERT OR IGNORE INTO versions(memory,digest,title,saved,revision,body,conflict) VALUES(?,?,?,?,?,?,?)`, id, hash, title, saved, rev, body, conflict)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}
func (s *Store) provenance(m *Memory) error {
	rows, err := s.db.Query(`SELECT id,title,project,source,file,url,channel,writer,at FROM memories
 WHERE fingerprint=? AND archived=? ORDER BY saved,id`, m.key, m.Archived)
	if err != nil {
		return err
	}
	for rows.Next() {
		var o Origin
		if err = rows.Scan(&o.ID, &o.Title, &o.Project, &o.Source, &o.File, &o.URL, &o.Channel, &o.Writer, &o.At); err != nil {
			rows.Close()
			return err
		}
		m.Origins = append(m.Origins, o)
	}
	rows.Close()
	if rows.Err() != nil {
		return rows.Err()
	}
	vr, err := s.db.Query("SELECT digest,title,saved,revision,conflict,EXISTS(SELECT 1 FROM asset_links a WHERE a.memory=v.memory AND a.digest=v.digest) FROM versions v WHERE memory=? ORDER BY revision DESC,saved DESC", m.ID)
	if err != nil {
		return err
	}
	defer vr.Close()
	for vr.Next() {
		var v Version
		var timestamp float64
		if err = vr.Scan(&v.Hash, &v.Title, &v.Saved, &timestamp, &v.Conflict, &v.HasFile); err != nil {
			return err
		}
		v.Revised = sourceTime(timestamp)
		m.Versions = append(m.Versions, v)
	}
	return vr.Err()
}
func (s *Store) versionAPI(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/memories/{id}/versions/{hash}", func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		var ms []Message
		err := s.db.QueryRowContext(r.Context(), "SELECT body FROM versions WHERE memory=? AND digest=?", r.PathValue("id"), r.PathValue("hash")).Scan(&body)
		if err == nil {
			err = json.Unmarshal(body, &ms)
			if err == nil {
				err = applyRestored(s.db, r.PathValue("id"), r.PathValue("hash"), ms)
			}
		}
		respond(w, ms, err)
	})
	mux.HandleFunc("POST /api/memories/{id}/versions/{hash}/use", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			respond(w, nil, errors.New("无效请求"))
			return
		}
		id, hash := r.PathValue("id"), r.PathValue("hash")
		err := s.transact(func(tx *sql.Tx) error {
			m, err := readMemory(tx, id)
			if err != nil {
				return err
			}
			var title, oldHash string
			var rev, oldRev float64
			var data, oldBody []byte
			var edited bool
			if err = tx.QueryRow("SELECT body,revision,title FROM versions WHERE memory=? AND digest=?", id, hash).Scan(&data, &rev, &title); err != nil {
				return err
			}
			if err = tx.QueryRow("SELECT digest,body,revision,edited FROM memories WHERE id=?", id).Scan(&oldHash, &oldBody, &oldRev, &edited); err != nil {
				return err
			}
			if _, err = keepVersion(tx, id, oldHash, m.Title, m.Saved, oldRev, oldBody, false); err != nil {
				return err
			}
			if err = json.Unmarshal(data, &m.Messages); err != nil {
				return err
			}
			if !edited {
				m.Title = title
			}
			if _, err = tx.Exec("DELETE FROM versions WHERE memory=? AND digest=?", id, hash); err != nil {
				return err
			}
			fp := fingerprint(id, m.Messages)
			var key string
			if tx.QueryRow("SELECT blob FROM asset_links WHERE memory=? AND digest=?", id, hash).Scan(&key) == nil {
				fp = key
			}
			if _, err = tx.Exec(`UPDATE memories SET title=?,digest=?,body=?,count=?,revision=?,fingerprint=?,saved=? WHERE id=?`, m.Title, hash, data, len(m.Messages), max(rev, oldRev), fp, stamp(), id); err != nil {
				return err
			}
			return reindex(tx, &m)
		})
		respond(w, true, err)
	})
}
