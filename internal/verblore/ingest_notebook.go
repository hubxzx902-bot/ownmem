package verblore

import (
	"errors"
	"path"
	"regexp"
	"strings"
)

var docID = regexp.MustCompile(`(?i)--([a-z0-9_-]{8,80})\.(?:md|txt)$`)

func (b *batch) documentIdentity(m *Memory, name string) {
	// In a selected folder, the scoped relative path is the file identity.
	// A bare filename alone is not enough evidence to overwrite a previous upload.
	if b.relative != "" {
		m.File = excerpt(b.relative, 480)
		key := m.Source + "\x00" + m.Project + "\x00file:" + b.relative
		m.ID = "x_" + digest(key)[:32]
		if m.revision == 0 {
			_, m.revision = parseTime(b.modified)
		}
	}
	if m.Source == "NotebookLM" {
		section := "导出文档"
		lower := strings.ToLower("/" + b.relative)
		if strings.Contains(lower, "/notes/") || strings.Contains(lower, "/笔记/") {
			section = "笔记"
		}
		if strings.Contains(lower, "/sources/") || strings.Contains(lower, "/来源/") {
			section = "来源"
		}
		m.Tags = append(m.Tags, section)
		if parts := docID.FindStringSubmatch(name); len(parts) > 1 {
			m.ID = "x_" + digest("NotebookLM\x00" + m.Project + "\x00" + section + "\x00" + parts[1])[:32]
			if m.revision == 0 {
				_, m.revision = parseTime(b.modified)
			}
		}
	}
}
func (b *batch) notebook(name string, o object) error {
	book := first(o, "notebook_id", "notebookId", "id")
	project := first(o, "name", "title", "notebook_title")
	if project == "" {
		project = b.project
	}
	if book == "" {
		book = project
	}
	for _, set := range []struct{ Key, Label string }{{"notes", "笔记"}, {"sources", "来源"}, {"documents", "导出文档"}} {
		for _, value := range list(o[set.Key]) {
			node := obj(value)
			if node == nil {
				if text, ok := value.(string); ok {
					node = object{"text": text}
				} else {
					b.result.Empty++
					continue
				}
			}
			body := first(node, "markdown", "text", "content", "body", "extracted_text", "sourceText", "source_text", "noteContent")
			link := first(node, "url", "sourceUrl", "source_url")
			if !strings.HasPrefix(link, "https://") && !strings.HasPrefix(link, "http://") {
				link = ""
			}
			if body == "" {
				body = link
			}
			if body == "" {
				b.result.Empty++
				continue
			}
			key := first(node, "sourceId", "source_id", "noteId", "note_id", "id")
			if key == "" {
				key = link
			}
			if key == "" {
				key = digest(body)
			}
			title := first(node, "title", "name", "sourceTitle", "source_name")
			if title == "" {
				title = excerpt(strings.Split(body, "\n")[0], 75)
			}
			at, _ := parseTime(first(node, "created_at", "createdAt", "createTime"))
			modified, rev := parseTime(first(node, "updated_at", "updatedAt", "updateTime", "modifiedTime", "lastModified"))
			m := Memory{Meta: Meta{ID: "x_" + digest("NotebookLM\x00" + book + "\x00" + set.Key + "\x00" + key)[:32], Source: "NotebookLM", Title: excerpt(title, 230), Project: project, Kind: b.kind, Tags: []string{set.Label}, URL: link, At: at, UpdatedAt: modified, File: path.Base(name)}, Messages: []Message{{Role: "excerpt", Text: body}}, revision: rev}
			if b.project != "" && b.project != "收件箱" {
				m.Project = b.project
			}
			if strings.TrimSpace(body) == "" {
				b.result.Empty++
				continue
			}
			if err := b.save(&m); err != nil {
				return err
			}
		}
	}
	return nil
}
func checkRelative(s string) error {
	if s == "" || len(s) > 2048 || !validateText(s) || strings.Contains(s, "\\") || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "../") || path.Clean(s) != s {
		return errors.New("项目文件相对路径无效")
	}
	return nil
}
func portableEntry(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") || part == "node_modules" || part == "vendor" || part == "build" || part == "dist" || part == "target" || part == "__MACOSX" {
			return false
		}
	}
	switch ext := strings.ToLower(path.Ext(name)); ext {
	case ".md", ".txt", ".pdf", ".csv", ".docx", ".markdown":
		return true
	default:
		return isMedia(ext)
	}
}
