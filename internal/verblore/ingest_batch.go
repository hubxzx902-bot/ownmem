package verblore

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"path"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// All transports use a single transaction. ZIP members are read in place,
// never extracted to disk. A bad file cannot leave half an import behind.
type batch struct {
	channel, at, updated          string
	tx                            *sql.Tx
	ctx                           context.Context
	project, kind, source, note   string
	relative, modified, originURL string
	matcher                       projectMatcher
	autoExtract                   bool
	result                        Change
}

func (b *batch) save(m *Memory) error {
	m.Channel = b.channel
	if m.At == "" {
		m.At = b.at
	}
	if m.UpdatedAt == "" {
		m.UpdatedAt = b.updated
	}
	m.Project = strings.TrimSpace(m.Project)
	if m.Project == "" || m.Project == defaultProject {
		if b.project == "" || b.project == defaultProject {
			if inferred := b.matcher.inferByMention(m.Title, m.Messages); inferred != "" {
				m.Project = inferred
			}
		}
	} else {
		m.Project = b.matcher.canonicalAlias(m.Project)
	}
	beforeAdded, beforeUpdated := b.result.Added, b.result.Updated
	if err := saveMemory(b.tx, m, &b.result); err != nil {
		return err
	}
	if b.autoExtract && (b.result.Added > beforeAdded || b.result.Updated > beforeUpdated) && !projectExtractDisabledTx(b.tx, m.Project) {
		if err := deriveRules(b.tx, *m); err != nil {
			return err
		}
		if err := queueKnowledge(b.tx, m.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ingest(ctx context.Context, project, kind, source, note string, fn func(*batch) error) (Change, error) {
	if source != "" && !validSource(source) {
		return Change{}, errors.New("未知的数据来源")
	}
	if kind == "" {
		kind = "研究"
	}
	if len(note) > 65536 {
		return Change{}, errors.New("附件说明过长")
	}
	matcher := s.loadProjectMatcher()
	project = strings.TrimSpace(project)
	if project != "" && project != defaultProject {
		project = matcher.canonicalAlias(project)
	}
	b := batch{ctx: ctx, channel: "file", project: project, kind: kind, source: source, note: note, matcher: matcher, autoExtract: s.autoExtractEnabled()}
	err := s.transact(func(tx *sql.Tx) error {
		b.tx = tx
		if err := fn(&b); err != nil {
			return err
		}
		c := b.result
		if c.Added+c.Updated+c.Skipped+c.Removed+c.Empty+c.Conflicts == 0 {
			return errors.New("文件里没有可识别的内容")
		}
		return ctx.Err()
	})
	if err != nil {
		return Change{}, err
	}
	return b.result, nil
}

func (s *Store) importChats(ctx context.Context, r io.ReaderAt, size int64, project, kind string) (Change, error) {
	name := "conversations.json"
	var h [2]byte
	_, _ = r.ReadAt(h[:], 0)
	if bytes.Equal(h[:], []byte("PK")) {
		name = "conversations.zip"
	}
	return s.ingest(ctx, project, kind, "", "", func(b *batch) error { return b.file(name, r, size) })
}

func (s *Store) uploads(ctx context.Context, parts *multipart.Reader, project, kind, source string) (Change, error) {
	return s.ingest(ctx, project, kind, source, "", func(b *batch) error {
		seen := false
		for {
			p, err := parts.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return errors.New("上传中断或文件总量过大")
			}
			if p.FormName() == "via" && !seen {
				via, e := io.ReadAll(io.LimitReader(p, 10))
				p.Close()
				if e != nil || string(via) != "paste" {
					return errors.New("无效的导入方式")
				}
				b.channel = "paste"
				continue
			}
			if p.FormName() == "note" && !seen {
				note, e := io.ReadAll(io.LimitReader(p, 65537))
				if e != nil || len(note) > 65536 {
					return errors.New("附件说明过长")
				}
				b.note = string(note)
				p.Close()
				continue
			}
			if p.FormName() == "provider" || p.FormName() == "scene" {
				value, err := io.ReadAll(io.LimitReader(p, 96))
				if err != nil {
					return err
				}
				key := string(value)
				if p.FormName() == "provider" {
					if key != "" && !validSource(key) {
						return errors.New("不支持的数据来源")
					}
					b.source = key
				} else if key != "" {
					b.kind = key
				}
				p.Close()
				continue
			}
			if p.FormName() == "relative" || p.FormName() == "modified" {
				raw, err := io.ReadAll(io.LimitReader(p, 2049))
				if err != nil {
					return err
				}
				if p.FormName() == "relative" {
					if err = checkRelative(string(raw)); err != nil {
						return err
					}
					b.relative = string(raw)
				} else {
					b.modified = string(raw)
				}
				p.Close()
				continue
			}
			if p.FormName() != "file" || p.FileName() == "" {
				return errors.New("上传文件名无效")
			}
			seen = true
			name := path.Base(strings.ReplaceAll(p.FileName(), "\\", "/"))
			if b.relative != "" && path.Base(b.relative) != name {
				return errors.New("文件与相对路径不匹配")
			}
			if err = b.upload(name, p); err != nil {
				return fmt.Errorf("%s · %w", excerpt(name, 90), err)
			}
			p.Close()
			b.relative = ""
			b.modified = ""
			b.source = source
			b.kind = kind
			if b.kind == "" {
				b.kind = "研究"
			}
		}
		return nil
	})
}

func (b *batch) upload(name string, r io.Reader) error {
	// Spool just this part for random access to archives; never trust its filename.
	f, err := os.CreateTemp("", "verblore-part-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	n, err := io.Copy(f, io.LimitReader(r, maxArchive+1))
	if err != nil {
		return errors.New("无法完整读取上传文件")
	}
	return b.file(name, f, n)
}

func (b *batch) file(name string, r io.ReaderAt, size int64) error {
	if size <= 0 || size > maxArchive {
		return errors.New("空文件或超过 512 MB 上限")
	}
	hint := b.source
	if hint == "" {
		hint = sourceByName(b.relative + "/" + name)
		if hint == "" && isAntigravityTranscriptName(name) && strings.Contains("/"+b.relative, "/brain/") {
			hint = "Antigravity"
		}
		if hint == "" && (strings.EqualFold(name, "notes.json") || strings.EqualFold(name, "sources.json") || strings.EqualFold(name, "notebook.json")) {
			hint = "NotebookLM"
		}
	}
	name = path.Base(name)
	if strings.EqualFold(path.Ext(name), ".zip") {
		return b.archive(r, size, hint)
	}
	if size > maxJSON {
		return errors.New("单个文件超过 256 MB")
	}
	ext := strings.ToLower(path.Ext(name))
	if ext == ".docx" || ext == ".pdf" || isMedia(ext) {
		return b.attachment(name, r, size, hint)
	}
	return b.read(name, io.NewSectionReader(r, 0, size), hint)
}

func (b *batch) archive(r io.ReaderAt, size int64, hint string) error {
	z, err := zip.NewReader(r, size)
	if err != nil {
		return errors.New("ZIP 无法读取，请提供未加密的导出包")
	}
	remaining := uint64(maxJSON)
	count := 0
	for _, f := range z.File {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			continue
		}
		n := path.Base(f.Name)
		lower := strings.ToLower(f.Name)
		filename := strings.ToLower(n)
		typ := hint
		if b.source == "" {
			if recognized := sourceByName(f.Name); recognized != "" {
				typ = recognized
			}
		}
		if strings.Contains(lower, "/node_modules/") || strings.HasPrefix(lower, "__macosx/") || strings.HasPrefix(n, ".") {
			continue
		}
		if checkRelative(f.Name) != nil {
			continue
		}
		switch {
		case partFile.MatchString(n):
		case (typ == "Gemini" || typ == "Antigravity") && strings.HasSuffix(filename, ".json") && (strings.HasPrefix(filename, "session-") || strings.HasPrefix(filename, "chat-") || filename == "conversation.json"):
		case typ == "NotebookLM" && strings.HasSuffix(filename, ".json") && (strings.Contains("/"+lower, "/notes/") || strings.Contains("/"+lower, "/sources/")):
		case (typ == "NotebookLM" || hint == "") && (filename == "notebook.json" || filename == "notes.json" || filename == "sources.json"):
			typ = "NotebookLM"
		case typ == "" && (strings.Contains("/"+lower, "/notes/") || strings.Contains("/"+lower, "/sources/")) && portableEntry(f.Name):
			typ = "NotebookLM"
		case (typ == "NotebookLM" || typ == "Antigravity" || typ == "Codex" || typ == "Gemini") && portableEntry(f.Name):
		case strings.HasSuffix(filename, ".json") && strings.Contains("/"+lower, "/chat_sessions/"):
			typ = "DeepSeek"
		case strings.HasPrefix(filename, "myactivity.") && (strings.Contains(lower, "gemini") || hint == "Gemini"):
			typ = "Gemini"
		case chatFilename.MatchString(n):
			typ = sourceByName(n)
		case (strings.HasSuffix(filename, ".jsonl") || strings.HasSuffix(filename, ".jsonl.zst")) && (sourceByName(n) != "" || hint == "Codex" || hint == "Gemini" || hint == "Antigravity" || isAntigravityTranscriptName(filename) && strings.Contains(lower, "/brain/")):
			if typ == "" {
				typ = sourceByName(n)
				if typ == "" && isAntigravityTranscriptName(filename) {
					typ = "Antigravity"
				}
			}
		case (typ == "Antigravity" || strings.Contains(lower, "/brain/")) && isPlan(filename):
			typ = "Antigravity"
		default:
			continue
		}
		count++
		if f.UncompressedSize64 > remaining || count > 20000 {
			return errors.New("导出包对话总量超过限制，请拆分导入")
		}
		remaining -= f.UncompressedSize64
		stream, err := f.Open()
		if err != nil {
			return errors.New("无法打开 ZIP 中的对话")
		}
		b.relative = f.Name
		b.modified = f.Modified.UTC().Format("2006-01-02T15:04:05Z")
		ext := strings.ToLower(path.Ext(n))
		if isMedia(ext) || ext == ".pdf" || ext == ".docx" {
			if f.UncompressedSize64 > 64<<20 {
				stream.Close()
				return errors.New("压缩包内附件超过 64 MB")
			}
			var blob []byte
			blob, err = io.ReadAll(io.LimitReader(stream, int64(f.UncompressedSize64)+1))
			if err == nil {
				err = b.attachment(n, bytes.NewReader(blob), int64(len(blob)), typ)
			}
		} else {
			err = b.read(n, io.LimitReader(stream, int64(f.UncompressedSize64)+1), typ)
		}
		b.relative = ""
		b.modified = ""
		stream.Close()
		if err != nil {
			return fmt.Errorf("%s · %w", excerpt(n, 90), err)
		}
	}
	if count == 0 {
		return errors.New("ZIP 内未找到已支持的对话文件")
	}
	return nil
}
func isPlan(name string) bool {
	switch strings.ToLower(path.Base(name)) {
	case "implementation_plan.md", "task.md", "walkthrough.md", "design.md", "implementation_plan.md.resolved", "task.md.resolved", "walkthrough.md.resolved":
		return true
	}
	return false
}
func (b *batch) read(name string, r io.Reader, hint string) error {
	switch strings.ToLower(path.Ext(name)) {
	case ".json":
		return b.parseJSON(r, name, hint)
	case ".zst":
		if !strings.HasSuffix(strings.ToLower(name), ".jsonl.zst") {
			return errors.New("仅支持压缩的 JSONL 会话")
		}
		decoder, err := zstd.NewReader(r, zstd.WithDecoderMaxMemory(64<<20), zstd.WithDecoderConcurrency(1))
		if err != nil {
			return err
		}
		defer decoder.Close()
		stream := &io.LimitedReader{R: decoder, N: maxJSON + 1}
		err = b.parseLog(stream, name, hint)
		if stream.N == 0 {
			return errors.New("解压后的会话超过 256 MB")
		}
		return err
	case ".jsonl", ".ndjson":
		return b.parseLog(r, name, hint)
	case ".html", ".htm":
		return b.activityPage(r, name)
	case ".md", ".txt", ".markdown", ".csv", ".resolved":
		buf, err := io.ReadAll(io.LimitReader(r, maxMarkdown+1))
		if err != nil || len(buf) > maxMarkdown || !validateText(string(buf)) {
			return errors.New("请使用不超过 16 MB 的 UTF-8 文本")
		}
		m, err := markdownChat(bytes.NewReader(buf), name, b.project, b.kind)
		if err == nil {
			if hint != "" && m.Source != hint {
				m.Source = hint
				m.ID = "d_" + digest(hint + "\x00" + strings.TrimSpace(strings.ReplaceAll(string(buf), "\r\n", "\n")))[:32]
			}
			if !chatFilename.MatchString(name) || hint == "NotebookLM" {
				b.documentIdentity(&m, name)
			}
			if len(m.Messages) == 0 {
				b.result.Empty++
				return nil
			}
			return b.save(&m)
		}
		if isPlan(name) && hint == "" {
			hint = "Antigravity"
		}
		if hint == "" {
			hint = "文档"
		}
		text := trimContent(strings.TrimPrefix(string(buf), "\ufeff"), b.kind)
		if text == "" {
			return errors.New("没有可保存的文字")
		}
		title := strings.TrimSpace(strings.TrimPrefix(strings.Split(text, "\n")[0], "# "))
		if len(title) > 240 || title == "" {
			title = name
		}
		return b.conversation(name, hint, "", title, "", "", []Message{{Role: "excerpt", Text: text}})
	default:
		return errors.New("未知文件类型，请导入对话导出包、文档、图片或音频")
	}
}
