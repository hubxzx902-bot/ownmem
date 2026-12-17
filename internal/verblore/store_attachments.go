package verblore

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

type Attachment struct {
	Name  string `json:"name"`
	Mime  string `json:"mime"`
	Bytes int64  `json:"bytes"`
}

type MemoryFile struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Path  string `json:"path,omitempty"`
	Mime  string `json:"mime"`
	Bytes int64  `json:"bytes"`
	Saved string `json:"saved,omitempty"`
}

type SyncFile struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Mime string `json:"mime,omitempty"`
	Data []byte `json:"data"`
}

const (
	maxSyncFileText   = 2 << 20
	maxSyncFileBinary = 6 << 20
	maxSyncFilesCount = 12
	maxSyncFilesTotal = 12 << 20
)

var textFileExt = map[string]string{
	".md":       "text/markdown; charset=utf-8",
	".markdown": "text/markdown; charset=utf-8",
	".txt":      "text/plain; charset=utf-8",
	".csv":      "text/plain; charset=utf-8",
	".tsv":      "text/plain; charset=utf-8",
	".json":     "text/plain; charset=utf-8",
	".yaml":     "text/plain; charset=utf-8",
	".yml":      "text/plain; charset=utf-8",
	".toml":     "text/plain; charset=utf-8",
	".xml":      "text/plain; charset=utf-8",
	".html":     "text/plain; charset=utf-8",
	".htm":      "text/plain; charset=utf-8",
	".css":      "text/plain; charset=utf-8",
	".js":       "text/plain; charset=utf-8",
	".mjs":      "text/plain; charset=utf-8",
	".cjs":      "text/plain; charset=utf-8",
	".ts":       "text/plain; charset=utf-8",
	".tsx":      "text/plain; charset=utf-8",
	".jsx":      "text/plain; charset=utf-8",
	".go":       "text/plain; charset=utf-8",
	".py":       "text/plain; charset=utf-8",
	".rs":       "text/plain; charset=utf-8",
	".java":     "text/plain; charset=utf-8",
	".kt":       "text/plain; charset=utf-8",
	".swift":    "text/plain; charset=utf-8",
	".c":        "text/plain; charset=utf-8",
	".cc":       "text/plain; charset=utf-8",
	".cpp":      "text/plain; charset=utf-8",
	".h":        "text/plain; charset=utf-8",
	".hpp":      "text/plain; charset=utf-8",
	".sh":       "text/plain; charset=utf-8",
	".zsh":      "text/plain; charset=utf-8",
	".bash":     "text/plain; charset=utf-8",
	".sql":      "text/plain; charset=utf-8",
	".log":      "text/plain; charset=utf-8",
	".svg":      "text/plain; charset=utf-8",
}

func initV8(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS memory_files (
			id TEXT PRIMARY KEY,
			memory TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
			source_path TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL,
			mime TEXT NOT NULL,
			bytes INTEGER NOT NULL,
			blob TEXT NOT NULL REFERENCES blobs(hash),
			saved TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS memory_files_memory ON memory_files(memory)`,
		`CREATE INDEX IF NOT EXISTS memory_files_blob ON memory_files(blob)`,
		`DROP TRIGGER IF EXISTS clear_blob`,
		`CREATE TRIGGER clear_blob AFTER DELETE ON asset_links BEGIN
			DELETE FROM blobs WHERE hash=old.blob
				AND NOT EXISTS(SELECT 1 FROM asset_links WHERE blob=old.blob)
				AND NOT EXISTS(SELECT 1 FROM memory_files WHERE blob=old.blob);
		END`,
		`DROP TRIGGER IF EXISTS clear_memory_file_blob`,
		`CREATE TRIGGER clear_memory_file_blob AFTER DELETE ON memory_files BEGIN
			DELETE FROM blobs WHERE hash=old.blob
				AND NOT EXISTS(SELECT 1 FROM asset_links WHERE blob=old.blob)
				AND NOT EXISTS(SELECT 1 FROM memory_files WHERE blob=old.blob);
		END`,
		`DROP TRIGGER IF EXISTS clear_memory_file_blob_update`,
		`CREATE TRIGGER clear_memory_file_blob_update AFTER UPDATE OF blob ON memory_files WHEN old.blob<>new.blob BEGIN
			DELETE FROM blobs WHERE hash=old.blob
				AND NOT EXISTS(SELECT 1 FROM asset_links WHERE blob=old.blob)
				AND NOT EXISTS(SELECT 1 FROM memory_files WHERE blob=old.blob);
		END`,
		`PRAGMA user_version=8`,
	}
	for _, stmt := range stmts {
		if _, err = tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func validateSyncFile(f SyncFile) (name, sourcePath, typ string, data []byte, ok bool) {
	sourcePath = strings.TrimSpace(strings.ReplaceAll(f.Path, "\\", "/"))
	name = strings.TrimSpace(f.Name)
	if name == "" && sourcePath != "" {
		name = path.Base(sourcePath)
	}
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "" || name == "." || name == "/" || len(name) > 200 || len(f.Data) == 0 {
		return "", "", "", nil, false
	}
	if len(sourcePath) > 1024 {
		sourcePath = excerpt(sourcePath, 1024)
	}
	ext := strings.ToLower(path.Ext(name))
	if t, isText := textFileExt[ext]; isText {
		if len(f.Data) > maxSyncFileText {
			return "", "", "", nil, false
		}
		text := string(f.Data)
		if !validateText(text) || privateText(text) {
			return "", "", "", nil, false
		}
		return name, sourcePath, t, f.Data, true
	}
	if len(f.Data) > maxSyncFileBinary {
		return "", "", "", nil, false
	}
	switch {
	case ext == ".pdf":
		if !bytes.HasPrefix(f.Data, []byte("%PDF-")) {
			return "", "", "", nil, false
		}
		return name, sourcePath, "application/pdf", f.Data, true
	case ext == ".docx":
		if _, err := docxText(f.Data); err != nil {
			return "", "", "", nil, false
		}
		return name, sourcePath, "application/vnd.openxmlformats-officedocument.wordprocessingml.document", f.Data, true
	case strings.HasPrefix(media[ext], "image/"):
		if http.DetectContentType(f.Data) != media[ext] {
			return "", "", "", nil, false
		}
		return name, sourcePath, media[ext], f.Data, true
	case strings.HasPrefix(media[ext], "audio/"):
		if !isAudio(f.Data, ext) {
			return "", "", "", nil, false
		}
		return name, sourcePath, media[ext], f.Data, true
	default:
		return "", "", "", nil, false
	}
}

func saveMemoryFilesTx(tx *sql.Tx, memoryID string, files []SyncFile) (int, error) {
	if memoryID == "" || len(files) == 0 {
		return 0, nil
	}
	changed := 0
	var total int64
	seen := map[string]bool{}
	now := stamp()
	for _, raw := range files {
		if len(seen) >= maxSyncFilesCount {
			break
		}
		name, sourcePath, typ, data, ok := validateSyncFile(raw)
		if !ok {
			continue
		}
		if total+int64(len(data)) > maxSyncFilesTotal {
			continue
		}
		key := sourcePath
		if key == "" {
			key = name
		}
		fileID := "f_" + digest(memoryID+"\x00"+key)[:24]
		if seen[fileID] {
			continue
		}
		seen[fileID] = true
		total += int64(len(data))

		sum := sha256.Sum256(data)
		blobKey := "asset:" + hex.EncodeToString(sum[:])

		var existingBlob, existingName, existingMime string
		err := tx.QueryRow("SELECT blob,name,mime FROM memory_files WHERE id=?", fileID).Scan(&existingBlob, &existingName, &existingMime)
		if err == nil && existingBlob == blobKey && existingName == name && existingMime == typ {
			continue
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return changed, err
		}
		if _, err = tx.Exec("INSERT OR IGNORE INTO blobs(hash,bytes) VALUES(?,?)", blobKey, data); err != nil {
			return changed, err
		}
		if _, err = tx.Exec(`INSERT INTO memory_files(id,memory,source_path,name,mime,bytes,blob,saved)
			VALUES(?,?,?,?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET
				source_path=excluded.source_path,
				name=excluded.name,
				mime=excluded.mime,
				bytes=excluded.bytes,
				blob=excluded.blob,
				saved=excluded.saved`,
			fileID, memoryID, sourcePath, name, typ, int64(len(data)), blobKey, now); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, nil
}

var media = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp", ".gif": "image/gif", ".png": "image/png",
	".mp3": "audio/mpeg", ".wav": "audio/wav", ".flac": "audio/flac", ".m4a": "audio/mp4", ".aac": "audio/aac", ".oga": "audio/ogg", ".ogg": "audio/ogg", ".opus": "audio/ogg", ".webm": "audio/webm",
}

func isMedia(ext string) bool { return media[ext] != "" }
func isAudio(buf []byte, ext string) bool {
	if len(buf) < 12 {
		return false
	}
	switch ext {
	case ".wav":
		return string(buf[:4]) == "RIFF" && string(buf[8:12]) == "WAVE"
	case ".mp3", ".aac":
		return string(buf[:3]) == "ID3" || buf[0] == 255 && buf[1]&224 == 224
	case ".flac":
		return string(buf[:4]) == "fLaC"
	case ".m4a":
		return string(buf[4:8]) == "ftyp"
	case ".oga", ".ogg", ".opus":
		return string(buf[:4]) == "OggS"
	case ".webm":
		return bytes.HasPrefix(buf, []byte{26, 69, 223, 163})
	}
	return false
}
func docxText(blob []byte) (string, error) {
	z, err := zip.NewReader(bytes.NewReader(blob), int64(len(blob)))
	if err != nil {
		return "", errors.New("DOCX 文件格式无效")
	}
	for _, entry := range z.File {
		if entry.Name != "word/document.xml" {
			continue
		}
		if entry.UncompressedSize64 > maxMarkdown {
			return "", errors.New("文档正文超出限制")
		}
		rd, err := entry.Open()
		if err != nil {
			return "", err
		}
		defer rd.Close()
		decoder := xml.NewDecoder(io.LimitReader(rd, maxMarkdown+1))
		var b strings.Builder
		for {
			token, err := decoder.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", errors.New("DOCX 内容损坏")
			}
			switch e := token.(type) {
			case xml.StartElement:
				switch e.Name.Local {
				case "t":
					var text string
					if decoder.DecodeElement(&text, &e) != nil {
						return "", errors.New("DOCX 文本格式错误")
					}
					b.WriteString(text)
				case "br":
					b.WriteByte('\n')
				case "tab":
					b.WriteByte('\t')
				}
			case xml.EndElement:
				if e.Name.Local == "p" {
					b.WriteByte('\n')
				}
			}
		}
		return strings.TrimSpace(b.String()), nil
	}
	return "", errors.New("缺少 DOCX 正文")
}
func (b *batch) attachment(name string, r io.ReaderAt, size int64, source string) error {
	if size > 64<<20 {
		return errors.New("单个附件不能超过 64 MB")
	}
	data, err := io.ReadAll(io.NewSectionReader(r, 0, size))
	if err != nil {
		return err
	}
	ext := strings.ToLower(path.Ext(name))
	typ := media[ext]
	kind := "文档"
	content := ""
	switch {
	case ext == ".docx":
		typ = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
		content, err = docxText(data)
		if err != nil {
			return err
		}
	case ext == ".pdf":
		typ = "application/pdf"
		if !bytes.HasPrefix(data, []byte("%PDF-")) {
			return errors.New("PDF 文件头无效")
		}
	case strings.HasPrefix(typ, "image/"):
		if http.DetectContentType(data) != typ {
			return errors.New("图片内容与格式不符")
		}
		kind = "图片"
	case strings.HasPrefix(typ, "audio/"):
		if !isAudio(data, ext) {
			return errors.New("音频内容与格式不符")
		}
		kind = "音频"
	default:
		return errors.New("附件格式暂不支持")
	}
	if source == "" {
		source = kind
	}
	sum := sha256.Sum256(data)
	blobKey := "asset:" + hex.EncodeToString(sum[:])
	id := "a_" + digest(source + "\x00" + b.project + "\x00" + blobKey)[:32]
	if content == "" {
		content = extractLocal(b.ctx, typ, data)
	}
	text := strings.TrimSpace(strings.TrimSpace(b.note) + "\n\n" + trimContent(content, b.kind))
	if text == "" {
		text = name
	}
	m := Memory{Meta: Meta{ID: id, Source: source, File: name, Title: excerpt(name, 230), Kind: b.kind, Project: b.project, Tags: []string{kind}}, Messages: []Message{{Role: "excerpt", Text: text}}}
	if b.relative != "" || source == "NotebookLM" {
		b.documentIdentity(&m, name)
	}
	m.assetKey = blobKey
	m.URL = b.originURL
	conflicts := b.result.Conflicts
	count := b.result.Added + b.result.Updated + b.result.Conflicts
	if err = b.save(&m); err != nil || b.result.Added+b.result.Updated+b.result.Conflicts == count {
		return err
	}
	if _, err = b.tx.Exec("INSERT OR IGNORE INTO blobs(hash,bytes) VALUES(?,?)", blobKey, data); err != nil {
		return err
	}
	var hash string
	if b.result.Conflicts > conflicts {
		if err = b.tx.QueryRow("SELECT digest FROM versions WHERE memory=? AND conflict=1 ORDER BY saved DESC LIMIT 1", m.ID).Scan(&hash); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if hash == "" {
		if err = b.tx.QueryRow("SELECT digest FROM memories WHERE id=?", m.ID).Scan(&hash); err != nil {
			return err
		}
	}
	_, err = b.tx.Exec("INSERT OR IGNORE INTO asset_links VALUES(?,?,?,?,?)", m.ID, hash, name, typ, blobKey)
	if err == nil && strings.HasPrefix(typ, "audio/") {
		jobID := "mj_" + digest(m.ID+"\x00"+blobKey)[:24]
		now := stamp()
		_, _ = b.tx.Exec(`INSERT OR IGNORE INTO media_jobs(id,memory,blob_hash,mime,status,created_at,updated_at) VALUES(?,?,?,?,'pending',?,?)`,
			jobID, m.ID, blobKey, typ, now, now)
	}
	return err
}
func (s *Store) enrich(m *Memory) error {
	facts, errInfo := s.visibleInsights(m.ID)
	if errInfo != nil {
		return errInfo
	}
	m.Insights = facts
	if err := s.provenance(m); err != nil {
		return err
	}
	e := s.db.QueryRow("SELECT body FROM summaries WHERE memory=?", m.ID).Scan(&m.Summary)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	fileRows, err := s.db.Query("SELECT id,name,source_path,mime,bytes,saved FROM memory_files WHERE memory=? ORDER BY saved ASC, id ASC", m.ID)
	if err != nil {
		return err
	}
	for fileRows.Next() {
		var mf MemoryFile
		if err = fileRows.Scan(&mf.ID, &mf.Name, &mf.Path, &mf.Mime, &mf.Bytes, &mf.Saved); err != nil {
			fileRows.Close()
			return err
		}
		m.Files = append(m.Files, mf)
	}
	fileRows.Close()
	if err = fileRows.Err(); err != nil {
		return err
	}
	if !strings.HasPrefix(m.key, "asset:") && !strings.HasPrefix(m.ID, "a_") {
		return nil
	}
	var f Attachment
	err = s.db.QueryRow(`SELECT l.name,l.mime,length(b.bytes) FROM memories m JOIN asset_links l ON l.memory=m.id AND l.digest=m.digest JOIN blobs b ON b.hash=l.blob WHERE m.id=?`, m.ID).Scan(&f.Name, &f.Mime, &f.Bytes)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.db.QueryRow("SELECT name,mime,length(data) FROM attachments WHERE memory=?", m.ID).Scan(&f.Name, &f.Mime, &f.Bytes)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil {
		m.Attachment = &f
	}
	return err
}
func (s *Store) serveAttachment(w http.ResponseWriter, r *http.Request) {
	var name, typ string
	var blob []byte
	id, ver := r.PathValue("id"), r.URL.Query().Get("version")
	err := s.db.QueryRowContext(r.Context(), `SELECT l.name,l.mime,b.bytes FROM asset_links l JOIN blobs b ON b.hash=l.blob JOIN memories m ON m.id=l.memory WHERE m.id=? AND l.digest=coalesce(nullif(?,''),m.digest)`, id, ver).Scan(&name, &typ, &blob)
	if errors.Is(err, sql.ErrNoRows) && ver == "" {
		err = s.db.QueryRowContext(r.Context(), "SELECT name,mime,data FROM attachments WHERE memory=?", id).Scan(&name, &typ, &blob)
	}
	if err != nil {
		respond(w, nil, err)
		return
	}
	disposition := "attachment"
	if isMedia(strings.ToLower(path.Ext(name))) && r.URL.Query().Get("download") != "1" {
		disposition = "inline"
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": name}))
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(blob))
}
func (s *Store) serveMemoryFile(w http.ResponseWriter, r *http.Request) {
	var name, typ string
	var blob []byte
	id := r.PathValue("id")
	err := s.db.QueryRowContext(r.Context(), `SELECT f.name,f.mime,b.bytes FROM memory_files f JOIN blobs b ON b.hash=f.blob WHERE f.id=?`, id).Scan(&name, &typ, &blob)
	if err != nil {
		respond(w, nil, err)
		return
	}
	disposition := "attachment"
	ext := strings.ToLower(path.Ext(name))
	if r.URL.Query().Get("download") != "1" && (isMedia(ext) || (strings.HasPrefix(typ, "text/") && ext != ".svg" && ext != ".html" && ext != ".htm")) {
		disposition = "inline"
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": name}))
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(blob))
}
