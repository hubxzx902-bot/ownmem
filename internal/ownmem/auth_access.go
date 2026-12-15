package ownmem

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/time/rate"
)

const (
	passwordIterations = 600_000
	sessionLifetime    = 24 * time.Hour
	sessionCookie      = "ownmem_session"
	staticCookie       = "ownmem_static"
	maxSessions        = 32
)

type keyFile struct {
	Token string `json:"access_token"`
}
type ownerRecord struct {
	Email      string `json:"email"`
	Salt       []byte `json:"salt"`
	Hash       []byte `json:"pbkdf2_sha256"`
	Iterations int    `json:"iterations"`
}

type browserSession struct {
	host    string
	expires time.Time
}

// Only digests are held for bearer keys and session IDs. No authentication
// material goes into the memory database, snapshots or the settings API.
type accessControl struct {
	key          [32]byte
	ownerPath    string
	limiter      *rate.Limiter
	mu           sync.Mutex
	owner        *ownerRecord
	sessions     map[[32]byte]browserSession
	oauth        *mcpAuthorization
	publicOrigin string
	publicHost   string
}

func parsePublicURL(raw string) (string, string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return "", "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", "", errors.New("public-url 必须是干净的 https:// 域名地址")
	}
	return "https://" + u.Host, strings.ToLower(u.Hostname()), nil
}

func (a *accessControl) setPublicURL(raw string) error {
	origin, host, err := parsePublicURL(raw)
	if err != nil {
		return err
	}
	a.publicOrigin = origin
	a.publicHost = host
	if a.oauth != nil {
		a.oauth.publicOrigin = origin
		a.oauth.publicHost = host
	}
	return nil
}

func requestOriginFor(r *http.Request, publicOrigin, publicHost string) string {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	if publicOrigin != "" && strings.EqualFold(host, publicHost) {
		return publicOrigin
	}
	return "http://" + r.Host
}

func (a *accessControl) requestOrigin(r *http.Request) string {
	return requestOriginFor(r, a.publicOrigin, a.publicHost)
}

func randomSecret(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

// Publish a fully written private file exactly once. A second process can
// neither replace an owner nor see a half-written password record.
func createPrivate(path string, value any) error {
	return writePrivate(path, value, false)
}

// New accounts and bootstrap keys must never overwrite existing files. Mutable
// authorization records are replaced atomically, in the same private directory.
func writePrivate(path string, value any, replace bool) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".create-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(value)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if replace {
		return os.Rename(f.Name(), path)
	}
	return os.Link(f.Name(), path)
}

func readPrivate(path string, value any) error {
	return readPrivateLimit(path, value, 8192)
}

func readPrivateLimit(path string, value any, maxBytes int64) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > maxBytes {
		return errors.New("认证文件必须是仅本人可读的普通文件（权限 0600）")
	}
	buf, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if json.Unmarshal(buf, value) != nil {
		return errors.New("认证文件格式错误")
	}
	return nil
}

func readAccessKey(path string) (string, error) {
	var key keyFile
	if err := readPrivate(path, &key); err != nil {
		return "", err
	}
	if len(key.Token) < 32 || len(key.Token) > 256 || strings.IndexFunc(key.Token, func(r rune) bool { return r <= 32 || r >= 127 }) >= 0 {
		return "", errors.New("访问密钥无效")
	}
	return key.Token, nil
}

func openAccess(data string) (*accessControl, error) {
	dir := filepath.Join(data, "auth")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("认证目录必须私有（权限 0700）")
	}
	a := &accessControl{
		ownerPath: filepath.Join(dir, "account.json"),
		limiter:   rate.NewLimiter(rate.Every(5*time.Second), 8),
		sessions:  make(map[[32]byte]browserSession),
	}
	var owner ownerRecord
	err = readPrivate(a.ownerPath, &owner)
	if err == nil {
		if !validEmail(owner.Email) || len(owner.Salt) != 16 || len(owner.Hash) != sha256.Size || owner.Iterations != passwordIterations {
			return nil, errors.New("账户记录无效，拒绝启动")
		}
		a.owner = &owner
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	path := filepath.Join(dir, "settings.json")
	key, err := readAccessKey(path)
	if os.IsNotExist(err) && a.owner == nil {
		fresh := keyFile{Token: "sk-ownmem-" + base64.RawURLEncoding.EncodeToString(randomSecret(32))}
		if err = createPrivate(path, fresh); err != nil && !os.IsExist(err) {
			return nil, err
		}
		key, err = readAccessKey(path)
	}
	if err != nil {
		return nil, err
	}
	a.key = sha256.Sum256([]byte(key))
	a.oauth, err = openMCPAuthorization(dir, a.owner)
	if err != nil {
		return nil, err
	}
	return a, nil
}

func validEmail(email string) bool {
	if len(email) > 254 || !strings.Contains(email, "@") {
		return false
	}
	addr, err := mail.ParseAddress(email)
	return err == nil && addr.Address == email
}

func bearerToken(r *http.Request) string {
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		return ""
	}
	scheme, token, ok := strings.Cut(headers[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return ""
	}
	return token
}

func (a *accessControl) bearer(r *http.Request) bool {
	sum := sha256.Sum256([]byte(bearerToken(r)))
	return subtle.ConstantTimeCompare(sum[:], a.key[:]) == 1
}

func (a *accessControl) registered() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.owner != nil
}

func (a *accessControl) session(r *http.Request, remove bool) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	return a.validSession(sha256.Sum256([]byte(c.Value)), r.Host, remove)
}

// Cookies ignore TCP ports. A loopback callback (or its favicon) must not
// receive the credential for the API. The root-path digest works only for
// embedded files, never for account operations, attachments or memory data.
func (a *accessControl) staticSession(r *http.Request) bool {
	c, err := r.Cookie(staticCookie)
	if err != nil {
		return false
	}
	path := r.URL.Path
	if path != "/" && path != "/extension.zip" {
		info, err := fs.Stat(webFiles, strings.TrimPrefix(path, "/"))
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	b, err := base64.RawURLEncoding.DecodeString(c.Value)
	return err == nil && len(b) == sha256.Size && a.validSession([32]byte(b), r.Host, false)
}

func (a *accessControl) validSession(id [32]byte, host string, remove bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[id]
	if !ok || s.host != host {
		return false
	}
	expired := !time.Now().Before(s.expires)
	if remove || expired {
		delete(a.sessions, id)
	}
	return !expired
}

func setSession(w http.ResponseWriter, r *http.Request, value string, seconds int, secure bool) {
	id := sha256.Sum256([]byte(value))
	isSecure := r.TLS != nil || secure
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: "/api", MaxAge: seconds,
		HttpOnly: true, Secure: isSecure, SameSite: http.SameSiteStrictMode})
	http.SetCookie(w, &http.Cookie{Name: staticCookie, Value: base64.RawURLEncoding.EncodeToString(id[:]), Path: "/", MaxAge: seconds,
		HttpOnly: true, Secure: isSecure, SameSite: http.SameSiteStrictMode})
	// Remove the old root-scoped session when upgrading.
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: isSecure, SameSite: http.SameSiteStrictMode})
}

func (a *accessControl) grant(w http.ResponseWriter, r *http.Request) {
	a.session(r, true)
	raw := base64.RawURLEncoding.EncodeToString(randomSecret(32))
	now := time.Now()
	a.mu.Lock()
	var oldest [32]byte
	var first time.Time
	for k, s := range a.sessions {
		if !now.Before(s.expires) {
			delete(a.sessions, k)
			continue
		}
		if first.IsZero() || s.expires.Before(first) {
			first = s.expires
			oldest = k
		}
	}
	if len(a.sessions) >= maxSessions {
		delete(a.sessions, oldest)
	}
	a.sessions[sha256.Sum256([]byte(raw))] = browserSession{r.Host, now.Add(sessionLifetime)}
	a.mu.Unlock()
	setSession(w, r, raw, int(sessionLifetime/time.Second), strings.HasPrefix(a.requestOrigin(r), "https://"))
	respond(w, true, nil)
}

func authError(w http.ResponseWriter, status int, reason string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": reason})
}

func (a *accessControl) signIn(w http.ResponseWriter, r *http.Request, register bool) {
	if register && a.registered() {
		authError(w, 409, "账户已注册，请直接登录")
		return
	}
	if register && !a.bearer(r) {
		authError(w, 401, "首次注册需要正确的访问密钥")
		return
	}
	if !a.limiter.Allow() {
		w.Header().Set("Retry-After", "5")
		authError(w, 429, "尝试过于频繁，请稍后重试")
		return
	}
	var in struct{ Email, Password string }
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if kind != "application/json" || decoder.Decode(&in) != nil || decoder.Decode(new(any)) != io.EOF {
		authError(w, 400, "请提交有效的登录信息")
		return
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if register {
		n := utf8.RuneCountInString(in.Password)
		if !validEmail(email) || n < 8 || n > 128 || strings.TrimSpace(in.Password) == "" {
			authError(w, 400, "请输入有效邮箱和 8 至 128 个字符的密码")
			return
		}
		owner := ownerRecord{Email: email, Salt: randomSecret(16), Iterations: passwordIterations}
		hash, err := pbkdf2.Key(sha256.New, in.Password, owner.Salt, owner.Iterations, 32)
		if err != nil {
			authError(w, 500, "无法创建账户")
			return
		}
		owner.Hash = hash
		a.mu.Lock()
		err = createPrivate(a.ownerPath, &owner)
		if err == nil {
			a.owner = &owner
		}
		a.mu.Unlock()
		if os.IsExist(err) {
			authError(w, 409, "账户已注册，请直接登录")
			return
		}
		if err != nil {
			authError(w, 500, "无法保存账户，请检查认证目录权限")
			return
		}
	} else {
		a.mu.Lock()
		owner := a.owner
		a.mu.Unlock()
		if owner == nil {
			authError(w, 401, "请先创建账户")
			return
		}
		hash, err := pbkdf2.Key(sha256.New, in.Password, owner.Salt, owner.Iterations, 32)
		if err != nil || subtle.ConstantTimeCompare(hash, owner.Hash) != 1 || email != owner.Email {
			authError(w, 401, "邮箱或密码错误")
			return
		}
	}
	a.grant(w, r)
}

// The Host, Origin, Fetch Metadata and CSP checks in serverHandler run first.
func (a *accessControl) serve(w http.ResponseWriter, r *http.Request, next http.Handler) {
	path := r.URL.Path
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if read {
		switch path {
		case "/mark.svg", "/login.css", "/login.js":
			next.ServeHTTP(w, r)
			return
		case "/index.html":
			http.Redirect(w, r, "/", http.StatusFound)
			return
		case "/api/auth/status":
			respond(w, map[string]bool{"registered": a.registered(), "authenticated": a.session(r, false)}, nil)
			return
		}
	}
	origin := a.requestOrigin(r)
	if r.Method == http.MethodPost {
		switch path {
		case "/api/auth/register", "/api/auth/login":
			a.signIn(w, r, path == "/api/auth/register")
			return
		case "/api/auth/logout":
			if r.Header.Get("Origin") != origin {
				authError(w, 403, "仅允许同源请求")
				return
			}
			a.session(r, true)
			setSession(w, r, "", -1, strings.HasPrefix(origin, "https://"))
			respond(w, true, nil)
			return
		}
	}
	if a.serveAuthorization(w, r) {
		return
	}
	if a.bearer(r) {
		next.ServeHTTP(w, r)
		return
	}
	if a.oauth.authorized(r) {
		next.ServeHTTP(w, r)
		return
	}
	// Machine endpoints never inherit browser permissions.
	if len(r.Header.Values("Authorization")) == 0 && !strings.HasPrefix(path, "/mcp") && path != "/api/hooks/context" && path != "/api/clip" && path != "/api/clip/search" && path != "/api/sync/session" && (a.session(r, false) || (read && a.staticSession(r))) {
		if !read && r.Header.Get("Origin") != origin {
			authError(w, 403, "仅允许同源请求")
			return
		}
		next.ServeHTTP(w, r)
		return
	}
	if read && path == "/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		http.ServeFileFS(w, r, webFiles, "login.tmpl")
		return
	}
	if mcpResource(path) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="Ownmem", resource_metadata="`+origin+`/.well-known/oauth-protected-resource`+path+`", scope="mcp"`)
	} else {
		w.Header().Set("WWW-Authenticate", `Bearer realm="Ownmem"`)
	}
	authError(w, http.StatusUnauthorized, "请先登录或提供有效的访问密钥")
}
