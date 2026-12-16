package verblore

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

func (b *batch) mobile(o object, name string) error {
	if str(o["verbloreCapture"]) != "1" && str(o["ownmemCapture"]) != "1" && str(o["supersleepCapture"]) != "1" {
		return errors.New("不支持的采集包版本")
	}
	for _, item := range list(o["records"]) {
		record := obj(item)
		source := first(record, "source")
		if source == "" {
			source = "移动端"
		}
		if !validSource(source) {
			return errors.New("采集包来源无效")
		}
		itemBatch := *b
		if dest := first(record, "project"); dest != "" && (b.project == "" || b.project == "收件箱") {
			itemBatch.project = dest
		}
		if kind := first(record, "kind"); kind != "" {
			itemBatch.kind = kind
		}
		itemBatch.originURL = first(record, "url")
		text := trimContent(first(record, "text"), itemBatch.kind)
		if itemBatch.channel == "file" {
			itemBatch.channel = "capture"
		}
		when := first(record, "occurred_at", "createdAt", "created_at", "create_time")
		// Legacy offline forms stamped the export action, not the conversation.
		if strings.HasPrefix(first(record, "id"), "mobile-") && first(record, "capturedAt") == "" {
			when = first(record, "occurred_at")
		}
		var err error
		if itemBatch.at, err = declaredTime(when); err != nil {
			return err
		}
		if itemBatch.updated, err = declaredTime(first(record, "updatedAt", "updated_at")); err != nil {
			return err
		}
		if err = checkTimeOrder(itemBatch.at, itemBatch.updated); err != nil {
			return err
		}
		if text != "" {
			if err := itemBatch.conversation(name, source, first(record, "id"), first(record, "title"), itemBatch.at, itemBatch.updated, []Message{{Role: "excerpt", Text: text}}); err != nil {
				return err
			}
		}
		for _, entry := range list(record["files"]) {
			file := obj(entry)
			data, err := base64.StdEncoding.DecodeString(str(file["data"]))
			if err != nil || len(data) > 64<<20 {
				return errors.New("无法解码采集包附件")
			}
			itemBatch.note = excerpt(text, 600)
			filename := path.Base(str(file["name"]))
			ext := strings.ToLower(path.Ext(filename))
			if ext != ".docx" && ext != ".pdf" && !isMedia(ext) {
				return errors.New("采集包内存在不支持的媒体格式")
			}
			if err := itemBatch.attachment(filename, bytes.NewReader(data), int64(len(data)), source); err != nil {
				return err
			}
		}
		b.result = itemBatch.result
	}
	return nil
}

func extensionZIP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename=verblore-extension.zip")
	archive := zip.NewWriter(w)
	defer archive.Close()
	for _, name := range []string{"manifest.json", "background.js", "content.js", "popup.html", "popup.js"} {
		data, err := fs.ReadFile(webFiles, "extension/"+name)
		if err != nil {
			return
		}
		part, err := archive.Create(name)
		if err != nil {
			return
		}
		if _, err = part.Write(data); err != nil {
			return
		}
	}
}
