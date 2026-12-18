package verblore

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"verblore/web"
)

var (
	webFiles     = web.Files
	webAssetETag = computeWebETag()
	gzipPool     = sync.Pool{
		New: func() any {
			gw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
			return gw
		},
	}
)

func computeWebETag() string {
	h := sha256.New()
	_ = fs.WalkDir(webFiles, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if b, e := fs.ReadFile(webFiles, p); e == nil {
			h.Write([]byte(p))
			h.Write(b)
		}
		return nil
	})
	return `"` + hex.EncodeToString(h.Sum(nil))[:16] + `"`
}

func isCacheableStaticAsset(p string) bool {
	if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/mcp") || p == "/" || p == "/index.html" || p == "/capture.html" {
		return false
	}
	return strings.HasSuffix(p, ".js") || strings.HasSuffix(p, ".css") || strings.HasSuffix(p, ".svg") || strings.HasSuffix(p, ".txt")
}

func isGzipSkipPath(p string) bool {
	return strings.HasPrefix(p, "/api/attachments/") || strings.HasPrefix(p, "/api/files/") || p == "/extension.zip"
}

func isCompressibleContentType(ct string) bool {
	if ct == "" {
		return false
	}
	ct = strings.ToLower(strings.Split(ct, ";")[0])
	return strings.HasPrefix(ct, "text/") || ct == "application/json" || ct == "application/javascript" || ct == "image/svg+xml"
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gw          *gzip.Writer
	status      int
	wroteHeader bool
	compressed  bool
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	g.status = code
	if code != http.StatusNoContent && code != http.StatusNotModified && isCompressibleContentType(g.Header().Get("Content-Type")) {
		g.Header().Del("Content-Length")
		g.Header().Set("Content-Encoding", "gzip")
		g.Header().Add("Vary", "Accept-Encoding")
		gw := gzipPool.Get().(*gzip.Writer)
		gw.Reset(g.ResponseWriter)
		g.gw = gw
		g.compressed = true
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		if g.Header().Get("Content-Type") == "" {
			g.Header().Set("Content-Type", http.DetectContentType(p))
		}
		g.WriteHeader(http.StatusOK)
	}
	if g.compressed && g.gw != nil {
		return g.gw.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gzipResponseWriter) Close() {
	if g.gw != nil {
		_ = g.gw.Close()
		g.gw.Reset(io.Discard)
		gzipPool.Put(g.gw)
		g.gw = nil
	}
}

func Run() {
	inbox := flag.String("inbox", "", "专用收件箱目录。须在设置页另行启用")
	port := flag.Int("port", 17836, "本地端口")
	docker := flag.Bool("container", false, "只在已限制为回环或可信反代发布的容器内使用")
	publicURL := flag.String("public-url", "", "可选，云端 HTTPS 对外访问根地址（如 https://mem.example.com），用于远程 OAuth MCP 与多端接入")
	serverURL := flag.String("server", "", "可选，客户端连接远端 Verblore 的 HTTPS 地址（供 -mcp-login / -mcp-stdio / -hook / -sync 使用）")
	remoteBind := flag.Bool("remote", false, "与 -bind-project 搭配，允许绑定未存在于当前服务器磁盘上的远端工作区路径")
	syncMode := flag.Bool("sync", false, "作为本机跨设备采集同步器运行，支持按 -workspace/-project 指定范围或增量推送")
	syncOnlyOnce := flag.Bool("sync-once", false, "与 -sync 搭配，执行一轮同步后退出")
	syncInterval := flag.Duration("sync-interval", 30*time.Second, "与 -sync 搭配的轮询间隔")
	syncStatePath := flag.String("sync-state", "", "可选，同步游标状态文件路径")
	syncProject := flag.String("project", "", "可选，与 -sync 搭配指定目标项目名")
	syncNewOnly := flag.Bool("sync-new-only", false, "可选，与 -sync 搭配仅同步启动基线之后的新对话")
	flushSpool := flag.Bool("flush-spool", false, "将本机远程 Stop Hook 待发队列推送到 Verblore 后退出")
	hookRefresh := flag.Bool("hook-refresh", false, "后台异步刷新本机远程 SessionStart Hook 缓存后退出")
	setupMode := flag.Bool("setup", false, "一键完成浏览器授权并安全合并 Codex / Antigravity 的 MCP 与 Hook 配置")
	deviceName := flag.String("device", "", "可选，与 -setup / -resume 搭配指定本机可读设备名（如 company-mac、home-win）")
	resumeID := flag.String("resume", "", "按记忆 ID（或 latest）拉取跨端续聊上下文并一键拉起 Codex 或 Antigravity 新会话")
	resumeBatch := flag.Int("resume-batch", 0, "一键拉取其他设备近期未收尾的活跃交接并批量创建 Antigravity 续聊会话（1 至 5）")
	resumeTurns := flag.Int("resume-turns", defaultResumeTurns, "与 -resume 搭配，附带最近几轮原文（0 表示仅摘要与结论，最多 16）")
	resumeNote := flag.String("resume-note", "", "与 -resume 搭配，补充给目标 AI 的下一步指示")
	resumePrint := flag.Bool("resume-print", false, "与 -resume 搭配，仅输出组装好的续聊提示词到标准输出而不拉起客户端")
	workerOnce := flag.Bool("worker-once", false, "作为本机 CLI 整理 Worker（兼容 codex 与 agy）从 Verblore 领单整理后退出")
	workerBackend := flag.String("worker-backend", defaultWorkerBackend, "本机 Worker 使用的 CLI 后端：auto（默认双端自动探测与降级）、codex、antigravity、codex,antigravity、antigravity,codex 或 off")
	workerModel := flag.String("worker-model", "", "可选，覆盖本机 CLI Worker 使用的模型名")
	workerMax := flag.Int("worker-max", defaultWorkerMaxJobs, "单次 -worker-once 最多处理的任务数（1 至 20）")
	workerTimeout := flag.Duration("worker-timeout", defaultWorkerTimeout, "单条本机 CLI 整理任务超时时间")
	workerForce := flag.Bool("worker-force", false, "强制本机 Worker 领单（即使云端当前未切换为本机 CLI Worker 模式）")
	dir := flag.String("data", "data", "数据库目录")
	repair := flag.String("repair-times", "", "从本地核验清单补齐缺失的对话时间后退出")
	backup := flag.String("backup", "", "导出完整 SQLite 快照后退出")
	backupInterval := flag.Duration("backup-interval", 0, "自动 SQLite 快照周期（如 24h；容器模式默认 24h，传 0 关闭）")
	backupKeep := flag.Int("backup-keep", defaultBackupKeep, "自动备份保留份数（1 至 90）")
	backupDir := flag.String("backup-dir", "", "可选，自动备份目录，默认位于数据目录下的 backups/")
	backupKeyFile := flag.String("backup-key-file", "", "可选，AES-256-GCM 加密备份密钥文件路径（权限 0600）；提供后自动生成 .sqlite.enc 加密备份")
	genBackupKey := flag.String("generate-backup-key", "", "生成随机备份加密密钥文件（权限 0600）后退出")
	decryptBackup := flag.String("decrypt-backup", "", "使用 -backup-key-file 离线解密 .sqlite.enc 备份文件（配合 -out）后退出")
	outPath := flag.String("out", "", "与 -decrypt-backup 搭配的输出文件路径")
	healthcheck := flag.Bool("healthcheck", false, "检查本机 /healthz 健康状态后退出（供容器 HEALTHCHECK 使用）")
	base := flag.String("ollama", "http://127.0.0.1:11434", "本地 Ollama 地址，留空禁用语义向量")
	model := flag.String("model", "qwen3-embedding:0.6b-q8_0", "Ollama 向量模型")
	hook := flag.String("hook", "", "从标准输入处理 codex 或 antigravity 事件")
	stdio := flag.Bool("mcp-stdio", false, "通过标准输入输出转发到已认证的本机 MCP 服务")
	login := flag.Bool("mcp-login", false, "在浏览器授权本机 MCP 转发器和 Hook，自动保存凭据")
	noBrowser := flag.Bool("no-browser", false, "仅输出 -mcp-login 的本机授权页地址")
	autoCapture := flag.String("auto-capture", "", "全局 Stop Hook 使用的本机记忆库绝对目录")
	mcpClient := flag.String("mcp-client", "codex", "stdio 客户端 codex 或 antigravity")
	workspace := flag.String("workspace", "", "项目绝对路径")
	project := flag.String("bind-project", "", "将上述工作区绑定到指定项目，启用本地召回和采集后退出")
	keepBinding := flag.Bool("keep-binding", false, "接入已有记忆库时保留工作区原有项目和别名，仅启用三个自动记忆开关")
	aliases := flag.String("aliases", "", "工作区别名，逗号分隔")
	flag.Parse()
	if *healthcheck {
		if err := runHealthcheck(*port); err != nil {
			log.Fatal(err)
		}
		return
	}
	if strings.TrimSpace(*genBackupKey) != "" {
		if err := generateBackupKeyFile(strings.TrimSpace(*genBackupKey)); err != nil {
			log.Fatal(err)
		}
		log.Printf("已生成备份加密密钥：%s（权限 0600，请妥善保管）", strings.TrimSpace(*genBackupKey))
		return
	}
	if strings.TrimSpace(*decryptBackup) != "" {
		if strings.TrimSpace(*backupKeyFile) == "" || strings.TrimSpace(*outPath) == "" {
			log.Fatal("-decrypt-backup 需同时提供 -backup-key-file 与 -out")
		}
		if err := decryptBackupFile(strings.TrimSpace(*decryptBackup), strings.TrimSpace(*outPath), strings.TrimSpace(*backupKeyFile)); err != nil {
			log.Fatal(err)
		}
		log.Printf("已解密备份至：%s", strings.TrimSpace(*outPath))
		return
	}
	backupIntervalSet := false
	resumeTurnsSet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "backup-interval" {
			backupIntervalSet = true
		}
		if f.Name == "resume-turns" {
			resumeTurnsSet = true
		}
	})
	if *docker && !backupIntervalSet {
		*backupInterval = defaultBackupInterval
	}
	if *backupInterval < 0 {
		log.Fatal("backup-interval 不能为负数")
	}
	if *noBrowser && !*login && !*setupMode || *login && (*stdio || *hook != "" || *project != "" || *setupMode) {
		log.Fatal("请单独运行 -mcp-login 或 -setup，需要时可加 -no-browser")
	}
	if *setupMode {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		report, err := runSetup(ctx, setupOptions{
			Server:        *serverURL,
			Port:          *port,
			Client:        *mcpClient,
			Workspace:     *workspace,
			Device:        *deviceName,
			NoBrowser:     *noBrowser,
			WorkerBackend: *workerBackend,
		})
		if err != nil {
			log.Fatal(err)
		}
		printSetupSummary(report)
		return
	}
	if *workerOnce {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		rep, err := runWorkerOnce(ctx, WorkerOptions{
			Server:  *serverURL,
			Port:    *port,
			Backend: *workerBackend,
			Model:   *workerModel,
			MaxJobs: *workerMax,
			Timeout: *workerTimeout,
			Force:   *workerForce,
		})
		if err != nil {
			log.Fatal(err)
		}
		if rep.Claimed > 0 || rep.Completed > 0 || rep.Failed > 0 {
			log.Printf("Verblore 本机 Worker 完成：后端 %v，认领 %d，完成 %d，失败 %d", rep.Used, rep.Claimed, rep.Completed, rep.Failed)
		}
		return
	}
	if *flushSpool {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
		defer cancel()
		_ = runFlushSpoolCLI(ctx, *serverURL, *mcpClient, *port)
		return
	}
	if *hookRefresh {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_ = refreshHookStartupCache(ctx, *mcpClient, *workspace, *serverURL, *port)
		return
	}
	if *login {
		adapter, err := adapterForServer(*mcpClient, *serverURL, *port)
		if err != nil {
			log.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := adapter.login(ctx, func(link string) { launchAuthorization(link, *noBrowser) }); err != nil {
			log.Fatal(err)
		}
		log.Printf("已授权 %s（%s），可在「记忆库设置 → MCP 授权」中撤销。", *mcpClient, adapter.origin)
		return
	}
	if *stdio {
		if err := remoteMCP(*workspace, *mcpClient, *serverURL, *port, os.Stdin, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *hook != "" {
		hookMain(*hook, *workspace, *autoCapture, *serverURL, *port)
		return
	}
	if *syncMode {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runSyncCLIWithOptions(ctx, *serverURL, *mcpClient, *syncStatePath, *port, *syncOnlyOnce, *syncInterval, syncOptions{
			Workspace: *workspace,
			Project:   *syncProject,
			NewOnly:   *syncNewOnly,
		}); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *resumeBatch > 0 {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if _, err := runResumeBatchCLI(ctx, ResumeCLIOptions{
			Client:    *mcpClient,
			Server:    *serverURL,
			Port:      *port,
			Workspace: *workspace,
			Project:   *syncProject,
			Device:    *deviceName,
			Turns:     *resumeTurns,
			TurnsSet:  resumeTurnsSet,
			Note:      *resumeNote,
			PrintOnly: *resumePrint,
			Batch:     *resumeBatch,
		}); err != nil {
			log.Fatal(err)
		}
		return
	}
	if strings.TrimSpace(*resumeID) != "" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if _, err := runResumeCLI(ctx, ResumeCLIOptions{
			ID:        *resumeID,
			Client:    *mcpClient,
			Server:    *serverURL,
			Port:      *port,
			Workspace: *workspace,
			Project:   *syncProject,
			Device:    *deviceName,
			Turns:     *resumeTurns,
			TurnsSet:  resumeTurnsSet,
			Note:      *resumeNote,
			PrintOnly: *resumePrint,
		}); err != nil {
			log.Fatal(err)
		}
		return
	}
	engine, err := newEngine(*base, *model)
	if err != nil {
		log.Fatal(err)
	}
	source := filepath.Join(*dir, "memories.sqlite")
	if *keepBinding && *project == "" {
		log.Fatal("-keep-binding 需与 -bind-project 一起使用")
	}
	if *backup != "" || *repair != "" || *keepBinding {
		if _, err = os.Stat(source); err != nil {
			log.Fatal("未找到已有记忆库")
		}
	}
	store, err := openStore(source, engine)
	if err != nil {
		log.Fatal(err)
	}
	defer store.db.Close()
	if *repair != "" {
		n, err := store.repairTimes(*repair)
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("已补齐 %d 条记忆、%d 条消息，跳过 %d 条", n.Records, n.Messages, n.Skipped)
		return
	}
	if *project != "" {
		if err := store.bindWorkspaceMode(Binding{Root: *workspace, Project: *project, Aliases: *aliases, Recall: true, Capture: true, Extract: true}, *keepBinding, *remoteBind); err != nil {
			log.Fatal(err)
		}
		if *keepBinding {
			w, ok := store.bindingFor(*workspace)
			if !ok || !w.Recall || !w.Capture || !w.Extract {
				log.Fatal("自动记忆开关未启用，请核对工作区")
			}
			log.Printf("已绑定 %q，recall、capture、extract 均已启用", w.Project)
		}
		return
	}
	if *inbox != "" {
		dest, e := filepath.Abs(*inbox)
		home, _ := os.UserHomeDir()
		if e != nil || dest == home || dest == store.cfg.dir || dest == filepath.Dir(dest) {
			log.Fatal("请指定独立的收件箱子目录")
		}
		store.cfg.inbox = dest
	}
	if *backup != "" {
		if err = store.backup(*backup); err != nil {
			log.Fatal(err)
		}
		return
	}
	var autoBackup BackupConfig
	if *backupInterval > 0 {
		autoBackup, err = store.normalizeBackupConfig(BackupConfig{
			Dir:      *backupDir,
			Interval: *backupInterval,
			Keep:     *backupKeep,
			KeyFile:  *backupKeyFile,
		})
		if err != nil {
			log.Fatal(err)
		}
		store.setBackupConfig(autoBackup)
	}
	addr := "127.0.0.1:" + strconv.Itoa(*port)
	auth, err := openAccess(*dir)
	if err != nil {
		log.Fatal(err)
	}
	if err = auth.setPublicURL(*publicURL); err != nil {
		log.Fatal(err)
	}
	baseURL := "http://" + addr
	if auth.publicOrigin != "" {
		baseURL = auth.publicOrigin
	}
	server := &http.Server{Addr: addr, Handler: store.serverHandler(baseURL, auth), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 3 * time.Minute, IdleTimeout: time.Minute}
	if *docker {
		server.Addr = "0.0.0.0:" + strconv.Itoa(*port)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go store.indexLoop(ctx)
	go store.inboxLoop(ctx)
	go store.automationLoop(ctx)
	go store.knowledgeLoop(ctx)
	go store.lifecycleLoop(ctx)
	go store.mediaLoop(ctx)
	if autoBackup.Interval > 0 {
		go store.backupLoop(ctx, autoBackup)
	}
	go func() {
		<-ctx.Done()
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		server.Shutdown(closeCtx)
	}()
	log.Printf("Verblore  http://%s", addr)
	if err = server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func runHealthcheck(port int) error {
	if port < 1 || port > 65535 {
		return errors.New("无效的本机端口")
	}
	client := loopbackClient(3 * time.Second)
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck HTTP %d", resp.StatusCode)
	}
	return nil
}

func respond(w http.ResponseWriter, x any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		status := http.StatusBadRequest
		msg := err.Error()
		if errors.Is(err, sql.ErrNoRows) {
			status = 404
			msg = "未找到记忆"
		}
		if strings.Contains(msg, "SQL") || strings.Contains(msg, "sqlite") || strings.Contains(msg, "database") || strings.Contains(msg, "/var/") {
			log.Printf("storage error: %s", msg)
			status = 500
			msg = "本地数据库暂不可用，请稍后重试"
		}
		w.WriteHeader(status)
		x = map[string]string{"error": msg}
	}
	json.NewEncoder(w).Encode(x)
}
func decode(w http.ResponseWriter, r *http.Request, x any) error {
	return decodeWithLimit(w, r, x, 2<<20)
}
func decodeWithLimit(w http.ResponseWriter, r *http.Request, x any, limit int64) error {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return errors.New("请提交 JSON 格式")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if dec.Decode(x) != nil || dec.Decode(&struct{}{}) != io.EOF {
		return errors.New("请求格式不正确或内容过长")
	}
	return nil
}
func (s *Store) serverHandler(base string, auth *accessControl) http.Handler {
	mux := http.NewServeMux()
	s.settingsAPI(mux)
	s.versionAPI(mux)
	s.libraryAPI(mux)
	s.automationAPI(mux, base)
	s.workerAPI(mux)
	s.profileAPI(mux, base)
	s.decisionAPI(mux, base)
	s.captureAndMediaAPI(mux)
	mux.HandleFunc("GET /api/attachments/{id}", s.serveAttachment)
	mux.HandleFunc("GET /api/files/{id}", s.serveMemoryFile)
	for path, client := range mcpResources {
		mux.Handle("POST "+path, s.mcpHandler(base, client))
	}
	mux.HandleFunc("GET /extension.zip", extensionZIP)
	mux.HandleFunc("GET /install.sh", serveInstallScript(auth))
	mux.HandleFunc("GET /install.ps1", servePowerShellInstallScript(auth))
	mux.HandleFunc("POST /api/clip", func(w http.ResponseWriter, r *http.Request) {
		var in Capture
		if err := decodeWithLimit(w, r, &in, 6<<20); err != nil {
			respond(w, nil, err)
			return
		}
		in.channel = "browser"
		result, err := s.capture(in)
		respond(w, result, err)
	})
	mux.HandleFunc("POST /api/clip/search", func(w http.ResponseWriter, r *http.Request) {
		var in SearchInput
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		if in.Limit <= 0 || in.Limit > 8 {
			in.Limit = 5
		}
		if in.Mode == "auto" {
			result, err := s.browserSuggest(r.Context(), base, in)
			respond(w, result, err)
			return
		}
		in.Mode = "manual"
		result, err := s.evidence(r.Context(), base, in)
		respond(w, result, err)
	})
	mux.HandleFunc("POST /api/clip/handoffs", func(w http.ResponseWriter, r *http.Request) {
		var in HandoffQuery
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		if in.Limit <= 0 || in.Limit > 5 {
			in.Limit = 3
		}
		hs, err := s.recentHandoffs(r.Context(), base, in)
		respond(w, map[string]any{"handoffs": hs}, err)
	})
	mux.HandleFunc("POST /api/sync/session", func(w http.ResponseWriter, r *http.Request) {
		var in SyncSessionRequest
		if err := decodeWithLimit(w, r, &in, 24<<20); err != nil {
			respond(w, nil, err)
			return
		}
		rec, err := s.syncSession(r.Context(), in)
		respond(w, rec, err)
	})
	mux.HandleFunc("GET /api/sync/status", func(w http.ResponseWriter, r *http.Request) {
		st, err := s.syncStatus(r.Context())
		respond(w, st, err)
	})
	mux.HandleFunc("GET /api/sessions", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		out, err := s.listSessions(r.Context(), base, SessionListInput{
			Project:          q.Get("project"),
			Workspace:        q.Get("workspace"),
			Repo:             q.Get("repo"),
			Remote:           q.Get("remote"),
			Source:           strings.Join(q["source"], ","),
			Device:           q.Get("device"),
			ExcludeDevice:    q.Get("exclude_device"),
			OtherDevicesOnly: q.Get("other_devices_only") == "1" || q.Get("other_devices_only") == "true",
			ActiveOnly:       q.Get("active_only") == "1" || q.Get("active_only") == "true",
			ThreadID:         q.Get("thread_id"),
			Query:            q.Get("q"),
			Limit:            limit,
			Offset:           offset,
		})
		respond(w, out, err)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.db.PingContext(ctx); err != nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"ok":false}`))
			return
		}
		respond(w, map[string]bool{"ok": true}, nil)
	})
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		f, err := s.facets()
		respond(w, f, err)
	})
	mux.HandleFunc("GET /api/memories", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		offset, _ := strconv.Atoi(q.Get("offset"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		result, err := s.search(r.Context(), Filter{WithInsights: true, Channel: q.Get("channel"), Q: q.Get("q"), View: q.Get("view"), Project: q.Get("project"), Source: strings.Join(q["source"], ","), Tag: q.Get("tag"), Sort: q.Get("sort"), Space: q.Get("space"), Lexical: q.Get("mode") == "keyword", Offset: offset, Limit: limit})
		respond(w, result, err)
	})
	mux.HandleFunc("GET /api/memories/{id}", func(w http.ResponseWriter, r *http.Request) {
		m, err := readMemory(s.db, r.PathValue("id"))
		if err == nil {
			err = s.enrich(&m)
			if err == nil {
				s.recordMemoryAccess(m.ID)
			}
		}
		respond(w, m, err)
	})
	mux.HandleFunc("POST /api/memories", func(w http.ResponseWriter, r *http.Request) {
		var in Capture
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		c, err := s.capture(in)
		respond(w, c, err)
	})
	mux.HandleFunc("PATCH /api/memories/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in Edit
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, true, s.edit(r.PathValue("id"), in))
	})
	mux.HandleFunc("DELETE /api/memories/{id}", func(w http.ResponseWriter, r *http.Request) {
		respond(w, true, s.remove(r.PathValue("id")))
	})
	mux.HandleFunc("POST /api/memories/batch", func(w http.ResponseWriter, r *http.Request) {
		var in BatchMemoryRequest
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		n, err := s.batchMemories(in)
		respond(w, map[string]int{"affected": n}, err)
	})
	mux.HandleFunc("POST /api/memories/purge-auto-archived", func(w http.ResponseWriter, r *http.Request) {
		n, err := s.purgeAutoArchived()
		respond(w, map[string]int{"deleted": n}, err)
	})
	mux.HandleFunc("POST /api/transcripts", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxArchive+(2<<20))
		parts, err := r.MultipartReader()
		if err != nil {
			respond(w, nil, errors.New("请选择导出文件或附件"))
			return
		}
		q := r.URL.Query()
		result, err := s.uploads(r.Context(), parts, q.Get("project"), q.Get("kind"), q.Get("source"))
		respond(w, result, err)
	})
	mux.HandleFunc("POST /api/import", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			respond(w, nil, errors.New("请选择 JSON 或 ZIP 文件"))
			return
		}
		f, err := os.CreateTemp("", "verblore-import-")
		if err != nil {
			respond(w, nil, err)
			return
		}
		defer os.Remove(f.Name())
		defer f.Close()
		n, err := io.Copy(f, http.MaxBytesReader(w, r.Body, maxArchive))
		if err != nil {
			respond(w, nil, errors.New("上传中断或文件超过 512 MB"))
			return
		}
		q := r.URL.Query()
		result, err := s.importChats(r.Context(), f, n, q.Get("project"), q.Get("kind"))
		respond(w, result, err)
	})
	// The on-disk index.html is a standalone launcher for file:// previews.
	// Always serve the app itself at the requested origin, including custom ports.
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		http.ServeFileFS(w, r, webFiles, "shell.tmpl")
	})
	mux.HandleFunc("GET /mobile", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		http.ServeFileFS(w, r, webFiles, "mobile.html")
	})
	fileServer := http.FileServerFS(webFiles)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if isCacheableStaticAsset(r.URL.Path) {
			w.Header().Set("ETag", webAssetETag)
			w.Header().Set("Cache-Control", "private, max-age=3600")
			if r.Header.Get("If-None-Match") == webAssetETag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		fileServer.ServeHTTP(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Restrict both browser origins and Host (including requests via container forwarding).
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		origin := r.Header.Get("Origin")
		site := r.Header.Get("Sec-Fetch-Site")
		allowedHost := host == "127.0.0.1" || host == "localhost" || host == "::1" ||
			(auth.publicHost != "" && strings.EqualFold(host, auth.publicHost))
		extTarget := r.Host == strings.TrimPrefix(base, "http://") || r.Host == strings.TrimPrefix(base, "https://") ||
			(auth.publicHost != "" && strings.EqualFold(host, auth.publicHost))
		extPath := r.URL.Path == "/api/clip" || r.URL.Path == "/api/clip/search" || r.URL.Path == "/api/clip/handoffs"
		if origin == "chrome-extension://afjolnojhgibafgadcmdmiikfepcdcdf" && extTarget && extPath && (r.Method == "OPTIONS" || r.Method == "POST") {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "POST")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			if r.Method == "OPTIONS" {
				w.WriteHeader(204)
				return
			}
			origin = ""
			site = ""
		}
		if r.URL.Path == "/capture.html" {
			w.Header().Set("Content-Disposition", "attachment; filename=Verblore-capture.html")
		}
		// The launcher can load this public icon, never an API response.
		launcherIcon := r.Method == http.MethodGet && r.URL.Path == "/mark.svg" &&
			(origin == "" || origin == "null") && r.Header.Get("Sec-Fetch-Dest") == "image"
		expectedOrigin := auth.requestOrigin(r)
		foreignOrigin := origin != "" && origin != expectedOrigin
		foreignRequest := site != "" && site != "none" && site != "same-origin" && r.Header.Get("Sec-Fetch-Mode") != "navigate"
		if !allowedHost || (!launcherIcon && (foreignOrigin || foreignRequest)) {
			http.Error(w, "仅允许受信地址同源访问", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(expectedOrigin, "https://") {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'; img-src 'self' data:")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if dev := sanitizeDeviceName(r.Header.Get(deviceHeaderName)); dev != "" {
			r = r.WithContext(withRequestDevice(r.Context(), dev))
		}
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") && !isGzipSkipPath(r.URL.Path) {
			gzw := &gzipResponseWriter{ResponseWriter: w}
			defer gzw.Close()
			auth.serve(gzw, r, mux)
			return
		}
		auth.serve(w, r, mux)
	})
}
