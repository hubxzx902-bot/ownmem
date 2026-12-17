package verblore

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The stdio adapter and its local Hook share an authorization, never the
// browser cookie. Keep it in Verblore's private client data, outside projects.
type adapterAuth struct {
	origin, resource, path, legacyPath string
}

type adapterCredentials struct {
	Resource string `json:"resource"`
	Access   string `json:"access_token"`
	Refresh  string `json:"refresh_token"`
	Expires  int64  `json:"expires_at"`
}

func normalizeServerOrigin(server string, port int) (origin, bucket string, err error) {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	if server == "" {
		if port < 1 || port > 65535 {
			return "", "", errors.New("无效的本机端口")
		}
		p := strconv.Itoa(port)
		return "http://127.0.0.1:" + p, p, nil
	}
	u, err := url.Parse(server)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", "", errors.New("无效的 Verblore 服务地址")
	}
	isLocal := u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && isLocal) {
		return "", "", errors.New("远程服务地址必须使用 https://")
	}
	origin = u.Scheme + "://" + u.Host
	if u.Scheme == "http" && u.Hostname() == "127.0.0.1" && u.Port() != "" {
		return origin, u.Port(), nil
	}
	return origin, "remote-" + digest(origin)[:12], nil
}

func adapterFor(platform string, port int) (adapterAuth, error) {
	return adapterForServer(platform, "", port)
}

func adapterForServer(platform, server string, port int) (adapterAuth, error) {
	if platform != "codex" && platform != "antigravity" {
		return adapterAuth{}, errors.New("无效的本机端口或 MCP 客户端")
	}
	origin, bucket, err := normalizeServerOrigin(server, port)
	if err != nil {
		return adapterAuth{}, errors.New("无效的本机端口或 MCP 客户端")
	}
	root, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(root) {
		return adapterAuth{}, errors.New("无法确定 Verblore 客户端凭据目录")
	}
	resource := origin + "/mcp"
	if platform == "antigravity" {
		resource += "/antigravity"
	}
	path := filepath.Join(root, "Verblore", "mcp", bucket, platform, "settings.json")
	legacyPath := filepath.Join(root, "Ownmem", "mcp", bucket, platform, "settings.json")
	return adapterAuth{origin, resource, path, legacyPath}, nil
}

func checkPrivateAdapterDir(targetPath string, create bool) error {
	dir := filepath.Dir(targetPath)
	// Check the components we own before creating anything below them. A
	// project-supplied link must never redirect a credential write.
	port := filepath.Dir(dir)
	mcp := filepath.Dir(port)
	app := filepath.Dir(mcp)
	if create {
		if err := os.MkdirAll(filepath.Dir(app), 0700); err != nil {
			return err
		}
	}
	for _, part := range []string{app, mcp, port, dir} {
		if create {
			if err := os.Mkdir(part, 0700); err != nil && !os.IsExist(err) {
				return err
			}
		}
		info, err := os.Lstat(part)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || hasInsecureUnixPerm(info.Mode()) {
			return errors.New("Verblore 客户端凭据目录必须私有（权限 0700）")
		}
	}
	return nil
}

func (a adapterAuth) directory(create bool) error {
	return checkPrivateAdapterDir(a.path, create)
}

func (a adapterAuth) readFrom(targetPath string) (adapterCredentials, error) {
	var key adapterCredentials
	if err := checkPrivateAdapterDir(targetPath, false); err != nil {
		return key, err
	}
	if err := readPrivate(targetPath, &key); err != nil {
		return key, err
	}
	if key.Resource != a.resource || !hasAccessTokenPrefix(key.Access) || !hasRefreshTokenPrefix(key.Refresh) {
		return key, errors.New("本机 MCP 凭据无效，请重新授权")
	}
	return key, nil
}

func (a adapterAuth) read() (adapterCredentials, error) {
	key, err := a.readFrom(a.path)
	if err == nil || !os.IsNotExist(err) || a.legacyPath == "" {
		return key, err
	}
	return a.readFrom(a.legacyPath)
}

func loopbackClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			ForceAttemptHTTP2:   true,
			MaxIdleConns:        16,
			MaxIdleConnsPerHost: 8,
			IdleConnTimeout:     90 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       timeout,
	}
}

var errReauthorize = errors.New("MCP 授权已失效，请使用 -mcp-login 重新授权")

func (a adapterAuth) exchange(ctx context.Context, form url.Values) (string, error) {
	form.Set("client_id", localAdapterID)
	form.Set("resource", a.resource)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.origin+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := loopbackClient(5 * time.Second)
	defer client.CloseIdleConnections()
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("无法连接本机 Verblore 授权服务")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusBadRequest {
		return "", errReauthorize
	}
	var t oauthTokens
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&t) != nil ||
		t.Type != "Bearer" || t.ExpiresIn < 60 || t.ExpiresIn > 86400 ||
		!hasAccessTokenPrefix(t.Access) || !hasRefreshTokenPrefix(t.Refresh) {
		return "", errors.New("本机 Verblore 未能签发凭据")
	}
	if err := a.directory(true); err != nil {
		return "", err
	}
	next := adapterCredentials{a.resource, t.Access, t.Refresh, start.Unix() + t.ExpiresIn}
	if err := writePrivate(a.path, next, true); err != nil {
		return "", errors.New("无法保存本机 MCP 凭据，请检查目录权限并重新授权")
	}
	return next.Access, nil
}

// Multiple processes may share one refresh token. Serialize rotation and
// re-read the committed result after acquiring the lock. A Hook's own
// sub-second context always wins over the normal client timeout.
func (a adapterAuth) access(ctx context.Context) (string, error) {
	return a.accessWithMargin(ctx, 60*time.Second)
}

func (a adapterAuth) accessWithMargin(ctx context.Context, margin time.Duration) (string, error) {
	if margin < time.Second {
		margin = time.Second
	}
	marginSec := int64(margin / time.Second)
	key, err := a.read()
	if err != nil {
		return "", err
	}
	if key.Expires > time.Now().Unix()+marginSec {
		return key.Access, nil
	}
	if err := a.directory(true); err != nil {
		return "", err
	}
	lock := filepath.Join(filepath.Dir(a.path), ".refresh")
	for {
		err = os.Mkdir(lock, 0700)
		if err == nil {
			break
		}
		if !os.IsExist(err) {
			return "", errors.New("无法锁定 MCP 凭据")
		}
		if st, e := os.Lstat(lock); e == nil && st.IsDir() && time.Since(st.ModTime()) > time.Minute {
			_ = os.Remove(lock)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
	defer os.Remove(lock)
	key, err = a.read()
	if err != nil {
		return "", err
	}
	if key.Expires > time.Now().Unix()+marginSec {
		return key.Access, nil
	}
	return a.exchange(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {key.Refresh}})
}

func (a adapterAuth) connected(ctx context.Context) (bool, error) {
	key, err := a.access(ctx)
	if os.IsNotExist(err) || errors.Is(err, errReauthorize) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	client := loopbackClient(5 * time.Second)
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.resource, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return false, errors.New("无法连接本机 Verblore")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 {
		return false, nil
	}
	if resp.StatusCode != 200 {
		return false, errors.New("无法核对现有 MCP 授权")
	}
	return true, nil
}

func (a adapterAuth) checkIssuer(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.origin+"/.well-known/oauth-authorization-server", nil)
	if err != nil {
		return err
	}
	client := loopbackClient(5 * time.Second)
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		return errors.New("无法连接本机 Verblore，请检查服务是否已启动及端口设置")
	}
	defer res.Body.Close()
	var meta struct {
		Issuer    string `json:"issuer"`
		Authorize string `json:"authorization_endpoint"`
		Token     string `json:"token_endpoint"`
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&meta) != nil ||
		meta.Issuer != a.origin || meta.Authorize != a.origin+authorizePath || meta.Token != a.origin+"/oauth/token" {
		return errors.New("此端口未提供 Verblore 账号授权，请核对端口并重启新版服务")
	}
	return nil
}

func launchAuthorization(link string, noBrowser bool) {
	if !noBrowser {
		var cmd *exec.Cmd
		switch runtime.GOOS {
		case "darwin":
			cmd = exec.Command("/usr/bin/open", link)
		case "windows":
			cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", link)
		default:
			cmd = exec.Command("xdg-open", link)
		}
		if cmd.Start() == nil {
			go cmd.Wait()
			fmt.Fprintln(os.Stderr, "请在浏览器中核对本次 Verblore 授权。")
			return
		}
	}
	fmt.Fprintln(os.Stderr, "请在本机浏览器打开以下授权页，勿转发链接。")
	fmt.Fprintln(os.Stderr, link)
}

// Only the explicit login command opens a browser. Neither stdio nor Hooks
// prompt the user on a missing, expired or revoked grant.
func (a adapterAuth) login(ctx context.Context, open func(string)) error {
	if err := a.checkIssuer(ctx); err != nil {
		return err
	}
	if err := a.directory(true); err != nil {
		return err
	}
	check, cancel := context.WithTimeout(ctx, 6*time.Second)
	ok, err := a.connected(check)
	cancel()
	if err != nil || ok {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return errors.New("无法启动本机 OAuth 回调")
	}
	host := listener.Addr().String()
	redirect := "http://" + host + "/verblore/callback"
	state, verifier := randomID(24), randomID(32)
	hash := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"response_type": {"code"}, "client_id": {localAdapterID}, "redirect_uri": {redirect}, "state": {state},
		"resource": {a.resource}, "scope": {"mcp hooks offline_access"},
		"code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])},
	}
	result := make(chan error, 1)
	var once sync.Once
	server := http.Server{ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		v, e := url.ParseQuery(r.URL.RawQuery)
		if e != nil || r.Method != http.MethodGet || r.Host != host || r.URL.Path != "/verblore/callback" ||
			!singleValues(v) || v.Get("state") != state || v.Get("iss") != a.origin {
			http.Error(w, "无效的授权回调", 400)
			return
		}
		once.Do(func() {
			var outcome error
			if v.Get("error") != "" || v.Get("code") == "" {
				outcome = errors.New("已取消 MCP 授权")
			} else {
				_, outcome = a.exchange(ctx, url.Values{
					"grant_type": {"authorization_code"}, "code": {v.Get("code")},
					"redirect_uri": {redirect}, "code_verifier": {verifier},
				})
			}
			if outcome == nil {
				fmt.Fprintln(w, "已连接 Verblore，可以关闭此页并返回客户端。")
			} else {
				fmt.Fprintln(w, outcome)
			}
			result <- outcome
		})
	})
	go func() {
		if e := server.Serve(listener); e != nil && e != http.ErrServerClosed {
			select {
			case result <- errors.New("本机授权回调失败"):
			default:
			}
		}
	}()
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = server.Shutdown(stop)
	}()
	open(a.origin + authorizePath + "?" + query.Encode())
	select {
	case <-ctx.Done():
		return errors.New("授权已超时，请重新运行 -mcp-login")
	case err := <-result:
		return err
	}
}
