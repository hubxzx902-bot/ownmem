package verblore

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type importRecord struct {
	File   string `json:"file"`
	At     string `json:"at"`
	Result string `json:"result"`
}

func (s *Store) recentImports() []importRecord {
	records := []importRecord{}
	rows, err := s.db.Query("SELECT path,finished,result FROM imports ORDER BY finished DESC LIMIT 8")
	if err != nil {
		return records
	}
	defer rows.Close()
	for rows.Next() {
		var rec importRecord
		if rows.Scan(&rec.File, &rec.At, &rec.Result) == nil {
			records = append(records, rec)
		}
	}
	return records
}
func (s *Store) inboxLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	last := map[string]string{}
	for {
		if s.cfg.active.Load().Inbox {
			next, err := s.scanInbox(ctx, last)
			if err == nil {
				last = next
			}
		} else {
			last = map[string]string{}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func (s *Store) scanInbox(ctx context.Context, last map[string]string) (map[string]string, error) {
	dir := s.cfg.inbox
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	next := map[string]string{}
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !s.cfg.active.Load().Inbox {
			return fs.SkipAll
		}
		if name == "." {
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".") || entry.Type()&fs.ModeSymlink != 0 {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		switch ext {
		case ".zip", ".json", ".jsonl", ".ndjson", ".html", ".htm", ".md", ".markdown", ".txt", ".pdf", ".csv", ".docx":
		default:
			if !isMedia(ext) && !isPlan(name) && !strings.HasSuffix(strings.ToLower(name), ".jsonl.zst") {
				return nil
			}
		}
		info, e := entry.Info()
		if e != nil || info.Size() == 0 {
			return nil
		}
		sig := fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
		next[name] = sig
		if last[name] != sig {
			return nil
		}
		var saved string
		if err = s.db.QueryRowContext(ctx, "SELECT stamp FROM imports WHERE path=?", name).Scan(&saved); err == nil && saved == sig {
			return nil
		}
		f, e := root.Open(name)
		if e != nil {
			return nil
		}
		defer f.Close()
		parts := strings.Split(name, "/")
		hint, project, kind := "", "收件箱", "研究"
		if len(parts) > 1 {
			hint = sourceByName(parts[0])
			if hint == "" {
				project = parts[0]
			} else if len(parts) > 2 {
				project = parts[1]
			}
		}
		if hint == "Codex" || hint == "Antigravity" || isPlan(name) {
			kind = "开发"
		}
		result, err := s.ingest(ctx, project, kind, hint, "", func(b *batch) error {
			b.relative = name
			b.channel = "inbox"
			b.modified = info.ModTime().UTC().Format(time.RFC3339Nano)
			return b.file(entry.Name(), f, info.Size())
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		desc := fmt.Sprintf("新增 %d · 更新 %d · 跳过 %d", result.Added, result.Updated, result.Skipped+result.Empty+result.Removed)
		if err != nil {
			desc = "未导入，检查文件格式后重新放入"
		}
		_, err = s.db.ExecContext(ctx, "INSERT OR REPLACE INTO imports VALUES(?,?,?,?)", name, sig, stamp(), desc)
		return err
	})
	return next, err
}
