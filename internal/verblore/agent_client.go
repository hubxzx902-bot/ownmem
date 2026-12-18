package verblore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// Pairing takes precedence even if a project still supplies a legacy key.
// A revoked or stale grant must not fall back to administrative access.
func clientKey(ctx context.Context, workspace, platform string, port int) (string, error) {
	return clientKeyForServer(ctx, workspace, platform, "", port)
}

func envFirst(keys ...string) string {
	for _, k := range keys {
		if v, ok := os.LookupEnv(k); ok {
			return v
		}
	}
	return ""
}

func clientKeyForServer(ctx context.Context, workspace, platform, server string, port int) (string, error) {
	if a, err := adapterForServer(platform, server, port); err == nil {
		key, err := a.access(ctx)
		if !os.IsNotExist(err) {
			return key, err
		}
	}
	if path := envFirst("VERBLORE_ACCESS_FILE", "OWNMEM_ACCESS_FILE"); path != "" {
		return readAccessKey(path)
	}
	if server != "" {
		return "", errors.New("远程服务请先运行 -mcp-login 完成授权或设置 VERBLORE_ACCESS_FILE")
	}
	key, err := readAccessKey(filepath.Join(workspace, ".local", "verblore-client", strconv.Itoa(port), "settings.json"))
	if os.IsNotExist(err) {
		if legacy, lerr := readAccessKey(filepath.Join(workspace, ".local", "ownmem-client", strconv.Itoa(port), "settings.json")); lerr == nil {
			return legacy, nil
		}
	}
	return key, err
}

func jsonRPCMeta(line []byte) (method string, isNotification bool) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(line, &msg) != nil {
		return "", false
	}
	idTrim := bytes.TrimSpace(msg.ID)
	isNotif := msg.Method != "" && (len(idTrim) == 0 || bytes.Equal(idTrim, []byte("null")))
	return msg.Method, isNotif
}

// The server uses stateless JSON responses. This adapter lets desktop clients
// use the private key file without storing credentials in their MCP config.
func remoteMCP(workspace, platform, server string, port int, input io.Reader, output io.Writer) error {
	client := loopbackClient(30 * time.Second)
	defer client.CloseIdleConnections()
	origin, _, err := normalizeServerOrigin(server, port)
	if err != nil {
		return err
	}
	url := origin + "/mcp"
	switch platform {
	case "antigravity":
		url += "/antigravity"
	case "codex":
	default:
		return errors.New("无效的 MCP 客户端")
	}
	cwd, _ := os.Getwd()
	scan := bufio.NewScanner(input)
	scan.Buffer(make([]byte, 64<<10), 2<<20)

	var keyMu sync.Mutex
	var cachedKey string
	var keyLoadedAt time.Time
	loadKey := func(force bool) (string, error) {
		keyMu.Lock()
		defer keyMu.Unlock()
		if !force && cachedKey != "" && time.Since(keyLoadedAt) < 2*time.Minute {
			return cachedKey, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		key, err := clientKeyForServer(ctx, workspace, platform, server, port)
		cancel()
		if err != nil {
			return "", err
		}
		cachedKey = key
		keyLoadedAt = time.Now()
		return key, nil
	}
	clearKey := func(bad string) {
		keyMu.Lock()
		if cachedKey == bad {
			cachedKey = ""
		}
		keyMu.Unlock()
	}

	var outMu sync.Mutex
	var errMu sync.Mutex
	var firstErr error
	setErr := func(e error) {
		if e == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
		}
		errMu.Unlock()
	}
	getErr := func() error {
		errMu.Lock()
		defer errMu.Unlock()
		return firstErr
	}

	forward := func(payload []byte, isNotification bool) error {
		var resp *http.Response
		var raw []byte
		for attempt := 0; attempt < 2; attempt++ {
			key, err := loadKey(attempt > 0)
			if err != nil {
				return fmt.Errorf("无法读取 MCP 凭据，请运行 verblore -mcp-login -mcp-client %s 或检查 VERBLORE_ACCESS_FILE", platform)
			}
			req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Authorization", "Bearer "+key)
			if dev := localDeviceName(); dev != "" {
				req.Header.Set(deviceHeaderName, dev)
			}
			resp, err = client.Do(req)
			if err != nil {
				return errors.New("无法连接 Verblore 服务")
			}
			raw, err = io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
				clearKey(key)
				continue
			}
			if resp.StatusCode == http.StatusUnauthorized {
				return errReauthorize
			}
			if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
				return fmt.Errorf("MCP 请求失败 (HTTP %d)", resp.StatusCode)
			}
			break
		}
		if isNotification || len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		outMu.Lock()
		err := json.NewEncoder(output).Encode(json.RawMessage(raw))
		outMu.Unlock()
		return err
	}

	sem := make(chan struct{}, 4)
	var reqWG sync.WaitGroup
	var notifWG sync.WaitGroup
	for scan.Scan() {
		if e := getErr(); e != nil {
			reqWG.Wait()
			return e
		}
		trimmed := bytes.TrimSpace(scan.Bytes())
		if len(trimmed) == 0 {
			continue
		}
		if !json.Valid(trimmed) {
			reqWG.Wait()
			return errors.New("无效的 MCP JSON")
		}
		payload := append([]byte(nil), withWorkspace(trimmed, cwd)...)
		method, isNotif := jsonRPCMeta(payload)
		if method == "initialize" {
			// Run initialize synchronously to validate credentials and warm the HTTP/2 connection first.
			if e := forward(payload, false); e != nil {
				return e
			}
			continue
		}
		if isNotif {
			// Stateless HTTP MCP notifications return empty 202; forward asynchronously so
			// notifications/initialized never head-of-line blocks tools/list.
			notifWG.Add(1)
			go func(body []byte) {
				defer notifWG.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				_ = forward(body, true)
			}(payload)
			continue
		}
		reqWG.Add(1)
		sem <- struct{}{}
		go func(body []byte) {
			defer reqWG.Done()
			defer func() { <-sem }()
			if e := forward(body, false); e != nil {
				setErr(e)
			}
		}(payload)
	}
	reqWG.Wait()
	if e := getErr(); e != nil {
		return e
	}
	// Give in-flight notifications a brief grace window without stalling process exit.
	done := make(chan struct{})
	go func() {
		notifWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(400 * time.Millisecond):
	}
	return scan.Err()
}

// A client may share one stdio process across workspaces. Its explicit
// workspace wins over the process directory. Never use the key directory.
func withWorkspace(line []byte, cwd string) []byte {
	var req map[string]json.RawMessage
	if cwd == "" || json.Unmarshal(line, &req) != nil || string(req["method"]) != `"tools/call"` {
		return line
	}
	var params, args map[string]json.RawMessage
	if json.Unmarshal(req["params"], &params) != nil || string(params["name"]) != `"memory_save"` ||
		json.Unmarshal(params["arguments"], &args) != nil || args == nil || args["workspace"] != nil {
		return line
	}
	args["workspace"], _ = json.Marshal(cwd)
	params["arguments"], _ = json.Marshal(args)
	req["params"], _ = json.Marshal(params)
	raw, _ := json.Marshal(req)
	return raw
}
