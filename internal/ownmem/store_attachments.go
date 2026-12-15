package ownmem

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
	if !strings.HasPrefix(m.key, "asset:") && !strings.HasPrefix(m.ID, "a_") {
		return nil
	}
	var f Attachment
	err := s.db.QueryRow(`SELECT l.name,l.mime,length(b.bytes) FROM memories m JOIN asset_links l ON l.memory=m.id AND l.digest=m.digest JOIN blobs b ON b.hash=l.blob WHERE m.id=?`, m.ID).Scan(&f.Name, &f.Mime, &f.Bytes)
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
