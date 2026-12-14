package main

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"flag"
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
	"syscall"
	"time"
)

//go:embed web
var files embed.FS

func main() {
	inbox := flag.String("inbox", "", "专用收件箱目录。须在设置页另行启用")
	port := flag.Int("port", 17836, "本地端口")
	docker := flag.Bool("container", false, "只在已限制为回环发布的容器内使用")
	dir := flag.String("data", "data", "数据库目录")
	repair := flag.String("repair-times", "", "从本地核验清单补齐缺失的对话时间后退出")
	backup := flag.String("backup", "", "导出完整 SQLite 快照后退出")
	base := flag.String("ollama", "http://127.0.0.1:11434", "本地 Ollama 地址，留空禁用语义向量")
	model := flag.String("model", "qwen3-embedding:0.6b-q8_0", "Ollama 向量模型")
	hook := flag.String("hook", "", "从标准输入处理 codex 或 antigravity 事件")
	workspace := flag.String("workspace", "", "项目绝对路径")
	project := flag.String("bind-project", "", "将上述工作区绑定到指定项目，启用本地召回和采集后退出")
	aliases := flag.String("aliases", "", "工作区别名，逗号分隔")
	flag.Parse()
	if *hook != "" {
		hookMain(*hook, *workspace, *port)
		return
	}
	engine, err := newEngine(*base, *model)
	if err != nil {
		log.Fatal(err)
	}
	source := filepath.Join(*dir, "memories.sqlite")
	if *backup != "" || *repair != "" {
		if _, err = os.Stat(source); err != nil {
			log.Fatal("未找到待备份的数据库")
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
		if err := store.bind(Binding{Root: *workspace, Project: *project, Aliases: *aliases, Recall: true, Capture: true, Extract: true}); err != nil {
			log.Fatal(err)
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
	addr := "127.0.0.1:" + strconv.Itoa(*port)
	server := &http.Server{Addr: addr, Handler: store.handler("http://" + addr), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 3 * time.Minute, IdleTimeout: time.Minute}
	if *docker {
		server.Addr = "0.0.0.0:" + strconv.Itoa(*port)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go store.indexLoop(ctx)
	go store.inboxLoop(ctx)
	go store.automationLoop(ctx)
	go store.knowledgeLoop(ctx)
	go func() {
		<-ctx.Done()
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		server.Shutdown(closeCtx)
	}()
	log.Printf("SuperSleep  http://%s", addr)
	if err = server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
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
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return errors.New("请提交 JSON 格式")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(x) != nil || dec.Decode(&struct{}{}) != io.EOF {
		return errors.New("请求格式不正确或内容过长")
	}
	return nil
}
func (s *Store) handler(base string) http.Handler {
	mux := http.NewServeMux()
	s.settingsAPI(mux)
	s.versionAPI(mux)
	s.libraryAPI(mux)
	s.automationAPI(mux, base)
	mux.HandleFunc("GET /api/attachments/{id}", s.serveAttachment)
	mux.Handle("POST /mcp", s.mcpHandler(base, "Codex"))
	mux.Handle("POST /mcp/other", s.mcpHandler(base, "其他"))
	for _, client := range []string{"Codex", "Claude", "Gemini", "Antigravity", "DeepSeek", "ChatGPT", "NotebookLM"} {
		mux.Handle("POST /mcp/"+strings.ToLower(client), s.mcpHandler(base, client))
	}
	mux.HandleFunc("GET /extension.zip", extensionZIP)
	mux.HandleFunc("POST /api/clip", func(w http.ResponseWriter, r *http.Request) {
		var in Capture
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		in.channel = "browser"
		result, err := s.capture(in)
		respond(w, result, err)
	})
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		f, err := s.facets()
		respond(w, f, err)
	})
	mux.HandleFunc("GET /api/memories", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		offset, _ := strconv.Atoi(q.Get("offset"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		result, err := s.search(r.Context(), Filter{WithInsights: true, Channel: q.Get("channel"), Q: q.Get("q"), View: q.Get("view"), Project: q.Get("project"), Source: strings.Join(q["source"], ","), Tag: q.Get("tag"), Sort: q.Get("sort"), Lexical: q.Get("mode") == "keyword", Offset: offset, Limit: limit})
		respond(w, result, err)
	})
	mux.HandleFunc("GET /api/memories/{id}", func(w http.ResponseWriter, r *http.Request) {
		m, err := readMemory(s.db, r.PathValue("id"))
		if err == nil {
			err = s.enrich(&m)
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
		f, err := os.CreateTemp("", "supersleep-import-")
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
	sub, _ := fs.Sub(files, "web")
	// The on-disk index.html is a standalone launcher for file:// previews.
	// Always serve the app itself at the requested origin, including custom ports.
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		http.ServeFileFS(w, r, sub, "shell.tmpl")
	})
	mux.Handle("GET /", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Restrict both browser origins and Host (including requests via container forwarding).
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		origin := r.Header.Get("Origin")
		site := r.Header.Get("Sec-Fetch-Site")
		if origin == "chrome-extension://afjolnojhgibafgadcmdmiikfepcdcdf" && r.Host == strings.TrimPrefix(base, "http://") && r.URL.Path == "/api/clip" && (r.Method == "OPTIONS" || r.Method == "POST") {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "POST")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			if r.Method == "OPTIONS" {
				w.WriteHeader(204)
				return
			}
			origin = ""
			site = ""
		}
		if r.URL.Path == "/capture.html" {
			w.Header().Set("Content-Disposition", "attachment; filename=SuperSleep-capture.html")
		}
		// The launcher can load this public icon, never an API response.
		launcherIcon := r.Method == http.MethodGet && r.URL.Path == "/mark.svg" &&
			(origin == "" || origin == "null") && r.Header.Get("Sec-Fetch-Dest") == "image"
		localHost := host == "127.0.0.1" || host == "localhost" || host == "::1"
		foreignOrigin := origin != "" && origin != "http://"+r.Host
		foreignRequest := site != "" && site != "none" && site != "same-origin" && r.Header.Get("Sec-Fetch-Mode") != "navigate"
		if !localHost || (!launcherIcon && (foreignOrigin || foreignRequest)) {
			http.Error(w, "仅允许本机同源访问", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'; img-src 'self' data:")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	})
}
