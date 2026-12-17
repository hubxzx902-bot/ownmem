package verblore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type QuickCaptureRequest struct {
	Title      string   `json:"title,omitempty"`
	Text       string   `json:"text,omitempty"`
	Project    string   `json:"project,omitempty"`
	Space      string   `json:"space,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	Source     string   `json:"source,omitempty"`
	Type       string   `json:"type,omitempty"`   // optional insight type: decision/principle/goal/preference/fact/pattern
	Topic      string   `json:"topic,omitempty"`
	Status     string   `json:"status,omitempty"` // default confirmed for explicit principle/goal/decision
	Locked     bool     `json:"locked,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	URL        string   `json:"url,omitempty"`
	OccurredAt string   `json:"occurred_at,omitempty"`
}

type SyncDocumentRequest struct {
	ExternalID string   `json:"external_id"`
	Source     string   `json:"source,omitempty"`
	Project    string   `json:"project,omitempty"`
	Space      string   `json:"space,omitempty"`
	Title      string   `json:"title"`
	Markdown   string   `json:"markdown"`
	URL        string   `json:"url,omitempty"`
	UpdatedAt  string   `json:"updated_at,omitempty"`
	OccurredAt string   `json:"occurred_at,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Kind       string   `json:"kind,omitempty"`
}

type MediaJobStatus struct {
	Pending int `json:"pending"`
	Done    int `json:"done"`
	Failed  int `json:"failed"`
}

type MediaWorkerJob struct {
	JobID      string `json:"job_id"`
	MemoryID   string `json:"memory_id"`
	BlobHash   string `json:"blob_hash"`
	Mime       string `json:"mime"`
	Title      string `json:"title"`
	Space      string `json:"space,omitempty"`
	LeaseUntil string `json:"lease_until"`
}

func (s *Store) quickCapture(ctx context.Context, req QuickCaptureRequest, fileName, fileMime string, fileData []byte) (Change, error) {
	sc := authScopeFromContext(ctx)
	normSpace := ""
	if strings.TrimSpace(req.Space) != "" {
		sp, ok := normalizeSpace(req.Space)
		if !ok {
			return Change{}, errors.New("空间必须为 work、personal、casual、vault 或留空")
		}
		normSpace = sp
	}
	if !sc.Unrestricted && len(sc.Spaces) > 0 && normSpace != "" && !slices.Contains(sc.Spaces, normSpace) {
		return Change{}, errors.New("当前令牌不允许写入该空间")
	}
	if normSpace == "" && !sc.Unrestricted && len(sc.Spaces) == 1 {
		normSpace = sc.Spaces[0]
	}

	source := strings.TrimSpace(req.Source)
	if source == "" {
		if len(fileData) > 0 && strings.HasPrefix(fileMime, "audio/") {
			source = "音频"
		} else {
			source = "移动端"
		}
	}
	if !validSource(source) {
		source = "移动端"
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "日常"
	}
	if !slices.Contains([]string{"开发", "研究", "日常"}, kind) {
		kind = "日常"
	}
	project := strings.TrimSpace(req.Project)
	if project == "" {
		if req.Type == "principle" || req.Type == "goal" || req.Type == "pattern" {
			project = profileDefaultProject
		} else {
			project = defaultProject
		}
	}

	text := strings.TrimSpace(req.Text)
	if len(fileData) > 0 {
		if len(fileData) > 32<<20 {
			return Change{}, errors.New("快捷上传文件不能超过 32 MB")
		}
		if fileName == "" {
			fileName = "capture"
		}
		fileName = path.Base(strings.ReplaceAll(fileName, "\\", "/"))
		if fileMime == "" {
			ext := strings.ToLower(path.Ext(fileName))
			fileMime = media[ext]
			if fileMime == "" {
				fileMime = http.DetectContentType(fileData)
			}
		}
		isAudioFile := strings.HasPrefix(strings.ToLower(fileMime), "audio/") || strings.HasSuffix(strings.ToLower(fileName), ".webm") || strings.HasSuffix(strings.ToLower(fileName), ".m4a") || strings.HasSuffix(strings.ToLower(fileName), ".mp3") || strings.HasSuffix(strings.ToLower(fileName), ".wav") || strings.HasSuffix(strings.ToLower(fileName), ".ogg")
		if isAudioFile && !strings.HasPrefix(strings.ToLower(fileMime), "audio/") {
			fileMime = "audio/webm"
		}
		if !isAudioFile && !strings.HasPrefix(strings.ToLower(fileMime), "image/") && fileMime != "application/pdf" {
			return Change{}, errors.New("快捷采集仅支持音频、图片或 PDF 文件")
		}
		extracted := ""
		if !isAudioFile {
			extracted = extractLocal(ctx, fileMime, fileData)
		}
		combined := strings.TrimSpace(strings.TrimSpace(text) + "\n\n" + strings.TrimSpace(extracted))
		if combined == "" {
			if isAudioFile {
				combined = "[语音速记 · 等待转写] " + fileName
			} else {
				combined = fileName
			}
		}
		title := strings.TrimSpace(req.Title)
		if title == "" {
			if isAudioFile {
				title = "语音速记 · " + time.Now().Format("01-02 15:04")
			} else {
				title = excerpt(strings.Split(combined, "\n")[0], 80)
			}
		}
		sum := sha256.Sum256(fileData)
		blobKey := "asset:" + hex.EncodeToString(sum[:])
		now := stamp()
		at := now
		timeSrc := "manual"
		if strings.TrimSpace(req.OccurredAt) != "" {
			if parsed, err := declaredTime(req.OccurredAt); err == nil && parsed != "" {
				at = parsed
			}
		}
		m := Memory{
			Meta: Meta{
				ID:          "a_" + digest("quick\x00"+source+"\x00"+project+"\x00"+blobKey+"\x00"+now)[:32],
				Title:       excerpt(title, 200),
				Source:      source,
				Project:     project,
				Kind:        kind,
				Tags:        req.Tags,
				At:          at,
				TimeSource:  timeSrc,
				URL:         req.URL,
				File:        fileName,
				Channel:     "capture",
				Writer:      "mobile",
				Space:       normSpace,
				SpaceLocked: normSpace != spaceUnassigned,
			},
			Messages: []Message{{Role: "user", Text: combined, At: at}},
			assetKey: blobKey,
			revision: float64(time.Now().UnixNano()),
		}
		var ch Change
		err := s.transact(func(tx *sql.Tx) error {
			if err := saveMemory(tx, &m, &ch); err != nil {
				return err
			}
			if ch.Removed > 0 {
				return nil
			}
			if _, err := tx.Exec("INSERT OR IGNORE INTO blobs(hash,bytes) VALUES(?,?)", blobKey, fileData); err != nil {
				return err
			}
			var hash string
			if err := tx.QueryRow("SELECT digest FROM memories WHERE id=?", m.ID).Scan(&hash); err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT OR IGNORE INTO asset_links VALUES(?,?,?,?,?)", m.ID, hash, fileName, fileMime, blobKey); err != nil {
				return err
			}
			if isAudioFile {
				jobID := "mj_" + digest(m.ID+"\x00"+blobKey)[:24]
				if _, err := tx.Exec(`INSERT OR IGNORE INTO media_jobs(id,memory,blob_hash,mime,status,created_at,updated_at) VALUES(?,?,?,?,'pending',?,?)`,
					jobID, m.ID, blobKey, fileMime, now, now); err != nil {
					return err
				}
			}
			return nil
		})
		return ch, err
	}

	// Text-only quick capture (optionally creating a confirmed principle/decision/goal insight).
	if text == "" {
		return Change{}, errors.New("请提供要记录的文字或语音文件")
	}
	if req.Type != "" && slices.Contains([]string{"principle", "goal", "preference", "fact", "pattern", "decision"}, strings.ToLower(strings.TrimSpace(req.Type))) {
		topic := strings.TrimSpace(req.Topic)
		if topic == "" {
			topic = strings.TrimSpace(req.Title)
		}
		if topic == "" {
			topic = excerpt(strings.Split(text, "\n")[0], 42)
		}
		locked := req.Locked
		if strings.ToLower(strings.TrimSpace(req.Type)) == "principle" {
			locked = true
		}
		return s.createProfileStatement(ctx, ProfileStatementInput{
			Type:      strings.ToLower(strings.TrimSpace(req.Type)),
			Topic:     topic,
			Statement: text,
			Space:     normSpace,
			Project:   project,
			Locked:    &locked,
		})
	}
	return s.capture(Capture{
		channel:    "capture",
		writer:     "mobile",
		Title:      req.Title,
		Text:       text,
		Project:    project,
		Space:      normSpace,
		Kind:       kind,
		Source:     source,
		Tags:       req.Tags,
		URL:        req.URL,
		OccurredAt: req.OccurredAt,
	})
}

func (s *Store) syncDocument(ctx context.Context, req SyncDocumentRequest) (Change, error) {
	sc := authScopeFromContext(ctx)
	extID := strings.TrimSpace(req.ExternalID)
	if extID == "" || utf8.RuneCountInString(extID) > 256 {
		return Change{}, errors.New("external_id 不能为空且不超过 256 字")
	}
	md := strings.TrimSpace(req.Markdown)
	if md == "" || len(md) > maxMarkdown {
		return Change{}, errors.New("文档正文不能为空且不超过 16 MB")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = excerpt(strings.Split(md, "\n")[0], 120)
	}
	normSpace := ""
	if strings.TrimSpace(req.Space) != "" {
		sp, ok := normalizeSpace(req.Space)
		if !ok {
			return Change{}, errors.New("空间必须为 work、personal、casual、vault 或留空")
		}
		normSpace = sp
	}
	if !sc.Unrestricted && len(sc.Spaces) > 0 && normSpace != "" && !slices.Contains(sc.Spaces, normSpace) {
		return Change{}, errors.New("当前令牌不允许写入该空间")
	}
	source := strings.TrimSpace(req.Source)
	if !validSource(source) {
		source = "文档"
	}
	project := strings.TrimSpace(req.Project)
	if project == "" {
		project = defaultProject
	}
	kind := strings.TrimSpace(req.Kind)
	if !slices.Contains([]string{"开发", "研究", "日常"}, kind) {
		kind = "研究"
	}
	at, err := declaredTime(req.OccurredAt)
	if err != nil {
		return Change{}, err
	}
	updated, err := declaredTime(req.UpdatedAt)
	if err != nil {
		return Change{}, err
	}
	if at == "" && updated != "" {
		at = updated
	}
	rev := float64(time.Now().UTC().UnixMicro()) / 1e6
	if updated != "" {
		if t, e := time.Parse(time.RFC3339, updated); e == nil {
			rev = float64(t.UnixMicro()) / 1e6
		}
	}
	m := Memory{
		Meta: Meta{
			ID:          "x_" + digest("doc\x00"+source+"\x00"+extID)[:32],
			Title:       excerpt(title, 220),
			Source:      source,
			Project:     project,
			Kind:        kind,
			Tags:        req.Tags,
			At:          at,
			UpdatedAt:   updated,
			URL:         req.URL,
			File:        extID,
			Channel:     "capture",
			Writer:      "sync-doc",
			Space:       normSpace,
			SpaceLocked: normSpace != spaceUnassigned,
		},
		Messages: []Message{{Role: "excerpt", Text: md, At: updated}},
		revision: rev,
	}
	var ch Change
	err = s.transact(func(tx *sql.Tx) error {
		if err := saveMemory(tx, &m, &ch); err != nil {
			return err
		}
		if ch.Removed == 0 && (ch.Added > 0 || ch.Updated > 0) {
			var hash string
			if e := tx.QueryRow("SELECT digest FROM memories WHERE id=?", m.ID).Scan(&hash); e == nil && hash != "" {
				retryAt := time.Now().UTC().Add(10 * time.Second).Format(time.RFC3339Nano)
				_, _ = tx.Exec(`INSERT OR REPLACE INTO knowledge_jobs(memory,digest,tries,retry_at,error,mode,claimed_by,claimed_until) VALUES(?,?,0,?,'','full','','')`, m.ID, hash, retryAt)
			}
		}
		return nil
	})
	return ch, err
}

// --- Async Audio Transcription (Local Whisper / Remote Worker / Budgeted External Whisper API) ---

func transcribeAudioLocal(ctx context.Context, data []byte, mimeType, language string) (string, error) {
	ext := ".webm"
	low := strings.ToLower(mimeType)
	switch {
	case strings.Contains(low, "mp4"), strings.Contains(low, "m4a"):
		ext = ".m4a"
	case strings.Contains(low, "mpeg"), strings.Contains(low, "mp3"):
		ext = ".mp3"
	case strings.Contains(low, "wav"):
		ext = ".wav"
	case strings.Contains(low, "ogg"):
		ext = ".ogg"
	}
	tmpDir, err := os.MkdirTemp("", "verblore-audio-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	inPath := filepath.Join(tmpDir, "input"+ext)
	if err := os.WriteFile(inPath, data, 0600); err != nil {
		return "", err
	}
	tctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	// Try whisper-cli (whisper.cpp) -> mlx_whisper -> whisper (OpenAI Python CLI).
	if bin, ok := defaultLookCLIBinary("whisper-cli"); ok {
		args := []string{"-f", inPath, "--no-timestamps"}
		if language != "" {
			args = append(args, "-l", language)
		}
		out, _, err := defaultExecWorkerCmd(tctx, bin, args, tmpDir, "", os.Environ())
		if err == nil && strings.TrimSpace(out) != "" {
			return strings.TrimSpace(out), nil
		}
	}
	if bin, ok := defaultLookCLIBinary("mlx_whisper"); ok {
		args := []string{inPath, "--output-format", "txt", "--output-dir", tmpDir}
		if language != "" {
			args = append(args, "--language", language)
		}
		if _, _, err := defaultExecWorkerCmd(tctx, bin, args, tmpDir, "", os.Environ()); err == nil {
			if b, err := os.ReadFile(filepath.Join(tmpDir, "input.txt")); err == nil && strings.TrimSpace(string(b)) != "" {
				return strings.TrimSpace(string(b)), nil
			}
		}
	}
	if bin, ok := defaultLookCLIBinary("whisper"); ok {
		args := []string{inPath, "--output_format", "txt", "--output_dir", tmpDir}
		if language != "" {
			args = append(args, "--language", language)
		}
		if _, _, err := defaultExecWorkerCmd(tctx, bin, args, tmpDir, "", os.Environ()); err == nil {
			if b, err := os.ReadFile(filepath.Join(tmpDir, "input.txt")); err == nil && strings.TrimSpace(string(b)) != "" {
				return strings.TrimSpace(string(b)), nil
			}
		}
	}
	return "", errors.New("未检测到本机音频转写命令（whisper-cli / mlx_whisper / whisper）")
}

func transcribeAudioExternal(ctx context.Context, cfg TranscribeSettings, data []byte, mimeType string) (string, error) {
	if cfg.ExternalBase == "" || cfg.ExternalModel == "" {
		return "", errors.New("外部语音转写配置不完整")
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	ext := ".webm"
	if strings.Contains(strings.ToLower(mimeType), "mp4") || strings.Contains(strings.ToLower(mimeType), "m4a") {
		ext = ".m4a"
	} else if strings.Contains(strings.ToLower(mimeType), "wav") {
		ext = ".wav"
	} else if strings.Contains(strings.ToLower(mimeType), "mpeg") || strings.Contains(strings.ToLower(mimeType), "mp3") {
		ext = ".mp3"
	}
	fw, err := mw.CreateFormFile("file", "audio"+ext)
	if err != nil {
		return "", err
	}
	if _, err = fw.Write(data); err != nil {
		return "", err
	}
	_ = mw.WriteField("model", cfg.ExternalModel)
	if cfg.Language != "" {
		_ = mw.WriteField("language", cfg.Language)
	}
	_ = mw.WriteField("response_format", "json")
	if err = mw.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.ExternalBase, "/")+"/audio/transcriptions", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if cfg.Key != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.Key)
	}
	resp, err := providersHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("外部转写接口返回 HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&parsed); err != nil {
		return "", errors.New("外部转写响应格式无效")
	}
	text := strings.TrimSpace(parsed.Text)
	if text == "" {
		return "", errors.New("外部转写返回空文本")
	}
	return text, nil
}

func (s *Store) applyTranscript(ctx context.Context, jobID, memoryID, transcript string) error {
	transcript = strings.TrimSpace(transcript)
	if transcript == "" || !validateText(transcript) {
		return errors.New("转写文本为空或格式无效")
	}
	err := s.transact(func(tx *sql.Tx) error {
		m, err := readMemory(tx, memoryID)
		if err != nil {
			return err
		}
		var oldDigest string
		if err := tx.QueryRow("SELECT digest FROM memories WHERE id=?", memoryID).Scan(&oldDigest); err != nil {
			return err
		}
		// Keep any user note written alongside the recording and append transcript cleanly.
		note := ""
		if len(m.Messages) > 0 {
			existing := strings.TrimSpace(m.Messages[0].Text)
			if existing != "" && !strings.HasPrefix(existing, "[语音速记 · 等待转写]") && existing != m.File {
				note = existing
			}
		}
		finalText := transcript
		if note != "" {
			finalText = note + "\n\n【语音转写】\n" + transcript
		}
		m.Messages = []Message{{Role: "user", Text: finalText, At: m.At}}
		body, err := json.Marshal(m.Messages)
		if err != nil {
			return err
		}
		var blobHash string
		_ = tx.QueryRow("SELECT blob FROM asset_links WHERE memory=? ORDER BY rowid DESC LIMIT 1", memoryID).Scan(&blobHash)
		newHash := digest(m.Title + "\x00" + string(body) + blobHash)
		prev := memoryPreviewText(m.Messages)
		if _, err := tx.Exec(`UPDATE memories SET body=?,digest=?,preview=?,saved=? WHERE id=?`, body, newHash, prev, stamp(), memoryID); err != nil {
			return err
		}
		// Keep original audio attachment linked to the updated memory digest.
		if oldDigest != newHash {
			_, _ = tx.Exec(`UPDATE OR IGNORE asset_links SET digest=? WHERE memory=? AND digest=?`, newHash, memoryID, oldDigest)
		}
		if err := reindex(tx, &m); err != nil {
			return err
		}
		if err := deriveHandoff(tx, &m); err != nil {
			return err
		}
		if err := deriveEntities(tx, &m); err != nil {
			return err
		}
		retryAt := time.Now().UTC().Add(15 * time.Second).Format(time.RFC3339Nano)
		_, _ = tx.Exec(`INSERT OR REPLACE INTO knowledge_jobs(memory,digest,tries,retry_at,error,mode,claimed_by,claimed_until) VALUES(?,?,0,?,'','full','','')`, memoryID, newHash, retryAt)
		_, err = tx.Exec(`UPDATE media_jobs SET status='done',error='',claimed_by='',claimed_until='',updated_at=? WHERE id=?`, stamp(), jobID)
		return err
	})
	if err == nil {
		s.vcache.invalidate()
	}
	return err
}

func (s *Store) workMedia(ctx context.Context) error {
	cfg := s.cfg.active.Load()
	if cfg == nil || (cfg.Transcribe.Mode != "local" && cfg.Transcribe.Mode != "external") {
		return nil
	}
	now := stamp()
	var jobID, memID, blobHash, mimeType string
	err := s.db.QueryRowContext(ctx, `SELECT j.id,j.memory,j.blob_hash,j.mime FROM media_jobs j JOIN memories m ON m.id=j.memory
 WHERE m.archived=0 AND j.status='pending' AND j.tries<3 AND j.retry_at<=? AND (j.claimed_until='' OR j.claimed_until<=?)
 ORDER BY j.created_at ASC LIMIT 1`, now, now).Scan(&jobID, &memID, &blobHash, &mimeType)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Hard guard: vault/no_external audio NEVER leaves via external Whisper API.
	if cfg.Transcribe.Mode == "external" && !s.allowExternalAPIForMemory(memID) {
		_, _ = s.db.ExecContext(ctx, `UPDATE media_jobs SET status='skipped_vault',error='私密空间音频禁止外发外部转写接口，可使用本机 Worker 转写',updated_at=? WHERE id=?`, stamp(), jobID)
		return nil
	}
	var data []byte
	if err := s.db.QueryRowContext(ctx, "SELECT bytes FROM blobs WHERE hash=?", blobHash).Scan(&data); err != nil {
		_, _ = s.db.ExecContext(ctx, `UPDATE media_jobs SET status='failed',error='音频原件不存在',updated_at=? WHERE id=?`, stamp(), jobID)
		return nil
	}
	var text string
	if cfg.Transcribe.Mode == "local" {
		text, err = transcribeAudioLocal(ctx, data, mimeType, cfg.Transcribe.Language)
	} else {
		text, err = transcribeAudioExternal(ctx, cfg.Transcribe, data, mimeType)
	}
	if err != nil {
		retryAt := time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339Nano)
		_, _ = s.db.ExecContext(ctx, `UPDATE media_jobs SET tries=tries+1,retry_at=?,error=?,updated_at=? WHERE id=?`, retryAt, excerpt(err.Error(), 140), stamp(), jobID)
		return err
	}
	return s.applyTranscript(ctx, jobID, memID, text)
}

func (s *Store) mediaLoop(ctx context.Context) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			_ = s.workMedia(ctx)
		}
	}
}

func (s *Store) mediaStatus(ctx context.Context) MediaJobStatus {
	var st MediaJobStatus
	_ = s.db.QueryRowContext(ctx, `SELECT
 count(*) FILTER(WHERE status IN ('pending','skipped_vault') AND tries<3),
 count(*) FILTER(WHERE status='done'),
 count(*) FILTER(WHERE status='failed' OR tries>=3)
 FROM media_jobs`).Scan(&st.Pending, &st.Done, &st.Failed)
	return st
}

func (s *Store) claimMediaWorkerJob(ctx context.Context, worker string, leaseSec int) (*MediaWorkerJob, error) {
	worker = sanitizeWorkerName(worker, "local-worker")
	lease := defaultWorkerLease
	if leaseSec >= 30 && leaseSec <= int(maxWorkerLease.Seconds()) {
		lease = time.Duration(leaseSec) * time.Second
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	leaseUntil := now.Add(lease).Format(time.RFC3339Nano)
	var job MediaWorkerJob
	err := s.transact(func(tx *sql.Tx) error {
		e := tx.QueryRowContext(ctx, `SELECT j.id,j.memory,j.blob_hash,j.mime,m.title,`+effectiveSpaceExpr+`
 FROM media_jobs j JOIN memories m ON m.id=j.memory
 WHERE m.archived=0 AND j.status IN ('pending','skipped_vault') AND j.tries<3 AND j.retry_at<=? AND (j.claimed_until='' OR j.claimed_until<=?)
 ORDER BY j.created_at ASC LIMIT 1`, nowStr, nowStr).Scan(&job.JobID, &job.MemoryID, &job.BlobHash, &job.Mime, &job.Title, &job.Space)
		if errors.Is(e, sql.ErrNoRows) {
			job.JobID = ""
			return nil
		}
		if e != nil {
			return e
		}
		_, e = tx.ExecContext(ctx, `UPDATE media_jobs SET claimed_by=?,claimed_until=?,updated_at=? WHERE id=?`, worker, leaseUntil, nowStr, job.JobID)
		job.LeaseUntil = leaseUntil
		return e
	})
	if err != nil || job.JobID == "" {
		return nil, err
	}
	return &job, nil
}

func (s *Store) captureAndMediaAPI(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/capture/quick", func(w http.ResponseWriter, r *http.Request) {
		ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if ct == "application/json" {
			var req QuickCaptureRequest
			if err := decodeWithLimit(w, r, &req, 4<<20); err != nil {
				respond(w, nil, err)
				return
			}
			ch, err := s.quickCapture(r.Context(), req, "", "", nil)
			respond(w, ch, err)
			return
		}
		if strings.HasPrefix(ct, "multipart/") {
			r.Body = http.MaxBytesReader(w, r.Body, 34<<20)
			if err := r.ParseMultipartForm(34 << 20); err != nil {
				respond(w, nil, errors.New("上传内容过大或格式无效"))
				return
			}
			req := QuickCaptureRequest{
				Title:      r.FormValue("title"),
				Text:       r.FormValue("text"),
				Project:    r.FormValue("project"),
				Space:      r.FormValue("space"),
				Kind:       r.FormValue("kind"),
				Source:     r.FormValue("source"),
				Type:       r.FormValue("type"),
				Topic:      r.FormValue("topic"),
				URL:        r.FormValue("url"),
				OccurredAt: r.FormValue("occurred_at"),
			}
			if rawTags := strings.TrimSpace(r.FormValue("tags")); rawTags != "" {
				for _, t := range strings.Split(rawTags, ",") {
					if t = strings.TrimSpace(t); t != "" {
						req.Tags = append(req.Tags, t)
					}
				}
			}
			var fileName, fileMime string
			var fileData []byte
			if f, hdr, err := r.FormFile("file"); err == nil {
				defer f.Close()
				fileName = hdr.Filename
				fileMime = hdr.Header.Get("Content-Type")
				fileData, err = io.ReadAll(io.LimitReader(f, 33<<20))
				if err != nil {
					respond(w, nil, errors.New("读取上传文件失败"))
					return
				}
			}
			ch, err := s.quickCapture(r.Context(), req, fileName, fileMime, fileData)
			respond(w, ch, err)
			return
		}
		respond(w, nil, errors.New("请使用 JSON 或 multipart/form-data 提交"))
	})

	mux.HandleFunc("POST /api/sync/document", func(w http.ResponseWriter, r *http.Request) {
		var req SyncDocumentRequest
		if err := decodeWithLimit(w, r, &req, 18<<20); err != nil {
			respond(w, nil, err)
			return
		}
		ch, err := s.syncDocument(r.Context(), req)
		respond(w, ch, err)
	})

	mux.HandleFunc("POST /api/media/worker/claim", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Worker       string `json:"worker"`
			LeaseSeconds int    `json:"lease_seconds"`
		}
		_ = decode(w, r, &in)
		job, err := s.claimMediaWorkerJob(r.Context(), in.Worker, in.LeaseSeconds)
		respond(w, map[string]any{"job": job, "status": s.mediaStatus(r.Context())}, err)
	})

	mux.HandleFunc("GET /api/media/worker/blob/{hash}", func(w http.ResponseWriter, r *http.Request) {
		hash := strings.TrimSpace(r.PathValue("hash"))
		var data []byte
		if err := s.db.QueryRowContext(r.Context(), "SELECT bytes FROM blobs WHERE hash=?", hash).Scan(&data); err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(data)
	})

	mux.HandleFunc("POST /api/media/worker/complete", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			JobID      string `json:"job_id"`
			MemoryID   string `json:"memory_id"`
			Transcript string `json:"transcript"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, true, s.applyTranscript(r.Context(), in.JobID, in.MemoryID, in.Transcript))
	})

	mux.HandleFunc("POST /api/media/worker/fail", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			JobID string `json:"job_id"`
			Error string `json:"error"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		retryAt := time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339Nano)
		_, err := s.db.ExecContext(r.Context(), `UPDATE media_jobs SET tries=tries+1,retry_at=?,error=?,claimed_by='',claimed_until='',updated_at=? WHERE id=?`,
			retryAt, excerpt(strings.TrimSpace(in.Error), 140), stamp(), in.JobID)
		respond(w, true, err)
	})
}

// Keep exec imported cleanly if refactored.
var _ = exec.LookPath
