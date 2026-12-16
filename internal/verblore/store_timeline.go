package verblore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// saved belongs to the library. An unknown source time stays unknown, even
// when an export file has a reliable modification time for version ordering.
func initTimeline(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`ALTER TABLE memories ADD COLUMN first_saved TEXT NOT NULL DEFAULT '';
ALTER TABLE memories ADD COLUMN source_updated TEXT NOT NULL DEFAULT '';
ALTER TABLE memories ADD COLUMN time_source TEXT NOT NULL DEFAULT '';
ALTER TABLE memories ADD COLUMN channel TEXT NOT NULL DEFAULT '';
ALTER TABLE memories ADD COLUMN writer TEXT NOT NULL DEFAULT '';
UPDATE memories SET first_saved=min(saved,coalesce((SELECT min(v.saved) FROM versions v WHERE v.memory=memories.id AND NOT v.conflict),saved));
UPDATE memories SET at='' WHERE substr(id,1,2)='m_';
UPDATE memories SET time_source='source' WHERE at<>'';
CREATE TABLE restored_times(
 memory TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 digest TEXT NOT NULL,seq INTEGER NOT NULL,at TEXT NOT NULL,PRIMARY KEY(memory,digest,seq)
);
CREATE INDEX IF NOT EXISTS project_sources ON memories(project,archived,source);
PRAGMA user_version=5;`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func seconds(n float64) float64 {
	switch {
	case math.IsNaN(n) || math.IsInf(n, 0) || n <= 0:
		return 0
	case n >= 1e17:
		n /= 1e9
	case n >= 1e14:
		n /= 1e6
	case n >= 1e11:
		n /= 1e3
	}
	if n > 253402300799 {
		return 0
	}
	return n
}
func sourceTime(n float64) string {
	if n = seconds(n); n == 0 {
		return ""
	}
	return time.UnixMicro(int64(math.Round(n * 1e6))).UTC().Format(time.RFC3339Nano)
}
func parseTime(raw string) (string, float64) {
	s := strings.TrimSpace(raw)
	if len(s) == 10 && s[4] == '-' {
		if t, err := time.Parse(time.DateOnly, s); err == nil {
			return s, float64(t.Unix())
		}
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil && n > 0 {
		return sourceTime(n), seconds(n)
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05Z07", "2006-01-02T15:04Z07:00", "2006-01-02 15:04Z07:00", "2006-01-02 15:04:05 -0700", "Jan 2, 2006, 3:04:05 PM MST"} {
		if t, err := time.Parse(layout, s); err == nil {
			if strings.HasSuffix(layout, "MST") && t.Location() != time.UTC && !strings.HasSuffix(s, " GMT") {
				continue
			}
			return t.UTC().Format(time.RFC3339Nano), float64(t.UnixMicro()) / 1e6
		}
	}
	return "", 0
}

// Official JSON uses numeric seconds. Some exporters serialize the same
// timestamps as decimal strings, ISO strings or null.
type wireTime string

func (w *wireTime) UnmarshalJSON(raw []byte) error {
	if string(raw) == "null" {
		return nil
	}
	s := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
	}
	at, _ := parseTime(s)
	*w = wireTime(at)
	return nil
}
func (w wireTime) revision() float64 { _, v := parseTime(string(w)); return v }

func declaredTime(s string) (string, error) {
	if strings.TrimSpace(s) == "" {
		return "", nil
	}
	if n, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && n < 1e8 {
		return "", errors.New("请填写完整的原始日期或 Unix 时间戳")
	}
	if at, _ := parseTime(s); at != "" {
		return at, nil
	}
	return "", errors.New("原始时间需为日期、带时区的 ISO 时间或 Unix 时间戳，未知时请留空")
}

// A date without an hour may refer to any time that day in the
// exporting device's zone. Reject only contradictory intervals.
func checkTimeOrder(at, updated string) error {
	if at == "" || updated == "" {
		return nil
	}
	_, a := parseTime(at)
	_, b := parseTime(updated)
	if len(at) == 10 && len(updated) != 10 {
		a -= 14 * 3600
	}
	if len(updated) == 10 && len(at) != 10 {
		b += 36 * 3600
	}
	if a > b {
		return errors.New("来源更新时间不能早于原始时间")
	}
	return nil
}

func (m *Memory) timeline() {
	if m.At != "" && m.TimeSource == "" {
		m.TimeSource = "source"
	}
	_, last := parseTime(m.UpdatedAt)
	for _, msg := range m.Messages {
		at, when := parseTime(msg.At)
		if at == "" {
			continue
		}
		if m.At == "" {
			m.At = at
			m.TimeSource = "message"
		}
		if when > last {
			last = when
			m.UpdatedAt = at
		}
	}
}

// Verified message dates are overlays keyed by the exact version. Keep the
// originally imported body, fingerprints, derived evidence and vectors intact.
func applyRestored(r reader, id, hash string, ms []Message) error {
	var raw string
	err := r.QueryRow(`SELECT json_group_object(seq,at) FROM restored_times WHERE memory=? AND digest=?`, id, hash).Scan(&raw)
	if err != nil || raw == "{}" {
		return err
	}
	var times map[int]string
	if err = json.Unmarshal([]byte(raw), &times); err != nil {
		return err
	}
	for i, v := range times {
		if i >= 0 && i < len(ms) && ms[i].At == "" {
			ms[i].At = v
		}
	}
	return nil
}

type timeRecord struct {
	ID, Expected, Thread, Source, At, Updated string
	Times                                     map[int]string
}
type repairCount struct {
	Records, Messages, Skipped int
}

func (s *Store) repairTimes(file string) (repairCount, error) {
	var count repairCount
	data, err := os.ReadFile(file)
	if err != nil {
		return count, err
	}
	var entries []timeRecord
	if err = json.Unmarshal(data, &entries); err != nil {
		return count, err
	}
	err = s.transact(func(tx *sql.Tx) error {
		for _, v := range entries {
			src := map[string]string{"codex-log": "Codex", "chatgpt-history": "ChatGPT", "antigravity-transcript": "Antigravity"}[v.Source]
			if src == "" || v.Thread == "" || v.Expected == "" {
				return errors.New("缺少原始会话校验信息")
			}
			m, err := readMemory(tx, v.ID)
			if errors.Is(err, sql.ErrNoRows) {
				count.Skipped++
				continue
			}
			if err != nil {
				return err
			}
			var hash string
			if err = tx.QueryRow("SELECT digest FROM memories WHERE id=?", v.ID).Scan(&hash); err != nil {
				return err
			}
			if m.Source != src || hash != v.Expected || m.At != "" || m.TimeSource == "manual" {
				count.Skipped++
				continue
			}
			at, start := parseTime(v.At)
			updated, end := parseTime(v.Updated)
			if at == "" || v.Updated != "" && (updated == "" || end < start) {
				return fmt.Errorf("%s 原始时间无效", v.ID)
			}
			for seq, raw := range v.Times {
				when, _ := parseTime(raw)
				if seq < 0 || seq >= len(m.Messages) || when == "" {
					return fmt.Errorf("%s 消息位置或时间无效", v.ID)
				}
				if m.Messages[seq].At != "" {
					continue
				}
				if _, err = tx.Exec("INSERT INTO restored_times(memory,digest,seq,at) VALUES(?,?,?,?)", v.ID, hash, seq, when); err != nil {
					return err
				}
				count.Messages++
			}
			if _, err = tx.Exec("UPDATE memories SET at=?,source_updated=?,time_source=? WHERE id=?", at, updated, v.Source, v.ID); err != nil {
				return err
			}
			count.Records++
		}
		return nil
	})
	if err != nil {
		return repairCount{}, err
	}
	return count, nil
}
