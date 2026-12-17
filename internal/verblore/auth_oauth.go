package verblore

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	localAdapterID  = "verblore-stdio"
	legacyAdapterID = "ownmem-stdio"
	authorizePath   = "/api/auth/authorize"
)

func isLocalAdapterID(id string) bool {
	return id == localAdapterID || id == legacyAdapterID
}

var (
	consentPage  = template.Must(template.ParseFS(webFiles, "authorize.tmpl"))
	pkceVerifier = regexp.MustCompile(`^[a-zA-Z0-9._~-]{43,128}$`)
)

// A single allowlist for HTTP dispatch, resource discovery and token binding.
var mcpResources = map[string]string{
	"/mcp": "Codex", "/mcp/codex": "Codex", "/mcp/antigravity": "Antigravity",
	"/mcp/gemini": "Gemini", "/mcp/claude": "Claude", "/mcp/chatgpt": "ChatGPT",
	"/mcp/deepseek": "DeepSeek", "/mcp/notebooklm": "NotebookLM", "/mcp/other": "其他",
}

func mcpResource(path string) bool {
	_, ok := mcpResources[path]
	return ok
}

func hasScope(scope, want string) bool {
	return slices.Contains(strings.Fields(scope), want)
}

type registeredClient struct {
	Name      string
	Origin    string
	Redirects []string
	Expires   time.Time
}

type consentRequest struct {
	ClientID, Name, Redirect, Resource, Scope string
	Challenge, State, Session, Account        string
	AllowedSpaces                             []string
	Expires                                   time.Time
}

func (a *mcpAuthorization) prune(now time.Time) {
	for k, v := range a.registrations {
		if !now.Before(v.Expires) {
			delete(a.registrations, k)
		}
	}
	for _, entries := range []map[string]consentRequest{a.pending, a.codes} {
		for k, v := range entries {
			if !now.Before(v.Expires) {
				delete(entries, k)
			}
		}
	}
}

// Called after the shared Host, Origin, Fetch Metadata and CSP checks, before
// accepting any Bearer key. Only a signed-in browser can grant or revoke access.
func (a *accessControl) serveAuthorization(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	origin := a.requestOrigin(r)
	read := r.Method == http.MethodGet
	const resourcePrefix = "/.well-known/oauth-protected-resource"
	switch {
	case read && (path == resourcePrefix || (strings.HasPrefix(path, resourcePrefix+"/") && mcpResource(strings.TrimPrefix(path, resourcePrefix)))):
		resource := strings.TrimPrefix(path, resourcePrefix)
		if resource == "" {
			resource = "/mcp"
		}
		respond(w, map[string]any{
			"resource": origin + resource, "authorization_servers": []string{origin},
			"scopes_supported": []string{"mcp"}, "bearer_methods_supported": []string{"header"},
		}, nil)
		return true
	case read && path == "/.well-known/oauth-authorization-server":
		respond(w, map[string]any{
			"issuer": origin, "authorization_endpoint": origin + authorizePath,
			"registration_endpoint": origin + "/oauth/register", "token_endpoint": origin + "/oauth/token",
			"response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"none"},
			"authorization_response_iss_parameter_supported": true, "scopes_supported": []string{"mcp", "offline_access"},
		}, nil)
		return true
	case r.Method == http.MethodPost && (path == "/oauth/register" || path == "/oauth/token"):
		if !a.registered() || len(r.Header.Values("Authorization")) != 0 || r.URL.RawQuery != "" {
			authError(w, 400, "invalid_request")
		} else if path == "/oauth/register" {
			a.oauth.register(w, r, origin)
		} else {
			a.oauth.token(w, r, origin)
		}
		return true
	case path == authorizePath, path == "/api/auth/grants", strings.HasPrefix(path, "/api/auth/grants/"):
		if len(r.Header.Values("Authorization")) != 0 || !a.session(r, false) {
			if read && path == authorizePath && len(r.Header.Values("Authorization")) == 0 {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				http.ServeFileFS(w, r, webFiles, "login.tmpl")
			} else {
				authError(w, 401, "请先登录记忆库")
			}
			return true
		}
		if !read && r.Header.Get("Origin") != origin {
			authError(w, 403, "仅允许同源请求")
			return true
		}
		c, _ := readSessionCookie(r)
		switch {
		case path == authorizePath && read:
			a.mu.Lock()
			owner := a.owner
			a.mu.Unlock()
			a.oauth.authorize(w, r, origin, digest(c.Value), owner)
		case path == authorizePath && r.Method == http.MethodPost:
			a.oauth.decide(w, r, origin, digest(c.Value))
		case path == "/api/auth/grants" && read:
			respond(w, a.oauth.list(), nil)
		case path == "/api/auth/grants/write-only" && r.Method == http.MethodPost:
			var in struct {
				Name          string   `json:"name"`
				AllowedSpaces []string `json:"allowed_spaces"`
			}
			if err := decode(w, r, &in); err != nil {
				authError(w, 400, err.Error())
				return true
			}
			a.mu.Lock()
			owner := a.owner
			a.mu.Unlock()
			if owner == nil {
				authError(w, 401, "请先创建账户")
				return true
			}
			g, token, err := a.oauth.createWriteOnly(origin, digest(string(owner.Salt)), in.Name, in.AllowedSpaces)
			if err != nil {
				authError(w, 400, err.Error())
				return true
			}
			respond(w, map[string]any{"grant": g, "token": token}, nil)
		case r.Method == http.MethodPatch && strings.HasPrefix(path, "/api/auth/grants/"):
			var in struct {
				Name            *string   `json:"name"`
				AllowedSpaces   *[]string `json:"allowed_spaces"`
				AllowedProjects *[]string `json:"allowed_projects"`
			}
			if err := decode(w, r, &in); err != nil {
				authError(w, 400, err.Error())
				return true
			}
			g, err := a.oauth.update(strings.TrimPrefix(path, "/api/auth/grants/"), in.Name, in.AllowedSpaces, in.AllowedProjects)
			if err == os.ErrNotExist {
				authError(w, 404, "授权已失效或已撤销")
			} else if err != nil {
				authError(w, 400, err.Error())
			} else {
				respond(w, g, nil)
			}
		case r.Method == http.MethodDelete && strings.HasPrefix(path, "/api/auth/grants/"):
			err := a.oauth.revoke(strings.TrimPrefix(path, "/api/auth/grants/"))
			if err == os.ErrNotExist {
				authError(w, 404, "授权已失效或已撤销")
			} else if err != nil {
				authError(w, 500, err.Error())
			} else {
				respond(w, true, nil)
			}
		default:
			authError(w, 405, "不支持此操作")
		}
		return true
	}
	return false
}

// No remote redirects, wildcards, credentials, client-supplied metadata URLs
// or query strings. Dynamic registrations bind the exact local callback.
func loopbackRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 512 || u.Scheme != "http" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || strings.ContainsAny(raw, "#%\\") ||
		u.Path == "/api" || strings.HasPrefix(u.Path, "/api/") ||
		!strings.HasPrefix(u.Path, "/") || strings.Contains(u.Path, "/.") || strings.Contains(u.Path, "//") || strings.Contains(u.Path, "..") {
		return false
	}
	port, err := strconv.Atoi(u.Port())
	return err == nil && port >= 1024 && port <= 65535 &&
		(u.Hostname() == "127.0.0.1" || u.Hostname() == "::1" || u.Hostname() == "localhost")
}

// validRedirectURI allows HTTPS OAuth callbacks (such as ChatGPT/Claude Remote
// MCP) only when Verblore is explicitly launched in -public-url cloud HTTPS mode.
func validRedirectURI(raw string, allowHTTPS bool) bool {
	if loopbackRedirect(raw) {
		return true
	}
	if !allowHTTPS {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 512 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || strings.ContainsAny(raw, "#%\\") ||
		u.Path == "/api" || strings.HasPrefix(u.Path, "/api/") ||
		!strings.HasPrefix(u.Path, "/") || strings.Contains(u.Path, "/.") || strings.Contains(u.Path, "//") || strings.Contains(u.Path, "..") {
		return false
	}
	return true
}

func validClientName(s string) bool {
	return s != "" && utf8.RuneCountInString(s) <= 64 && strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) < 0
}

func (a *mcpAuthorization) register(w http.ResponseWriter, r *http.Request, origin string) {
	var in struct {
		Name      string   `json:"client_name"`
		Redirects []string `json:"redirect_uris"`
		Method    string   `json:"token_endpoint_auth_method"`
		Grants    []string `json:"grant_types"`
		Responses []string `json:"response_types"`
	}
	if !a.limiter.Allow() {
		authError(w, 429, "temporarily_unavailable")
		return
	}
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	if kind != "application/json" || d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF ||
		(in.Method != "" && in.Method != "none") || len(in.Redirects) < 1 || len(in.Redirects) > 5 {
		authError(w, 400, "invalid_client_metadata")
		return
	}
	for _, redirect := range in.Redirects {
		if !validRedirectURI(redirect, a.publicOrigin != "") || strings.HasPrefix(redirect, origin+"/") {
			authError(w, 400, "invalid_redirect_uri")
			return
		}
	}
	for _, grant := range in.Grants {
		if grant != "authorization_code" && grant != "refresh_token" {
			authError(w, 400, "invalid_client_metadata")
			return
		}
	}
	if (len(in.Responses) > 0 && !slices.Equal(in.Responses, []string{"code"})) ||
		(len(in.Grants) > 0 && !slices.Contains(in.Grants, "authorization_code")) {
		authError(w, 400, "invalid_client_metadata")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		in.Name = "本机 MCP 客户端"
	}
	if !validClientName(in.Name) {
		authError(w, 400, "invalid_client_metadata")
		return
	}
	now := time.Now()
	id := randomID(24)
	a.mu.Lock()
	a.prune(now)
	if len(a.registrations) >= 256 {
		a.mu.Unlock()
		authError(w, 429, "temporarily_unavailable")
		return
	}
	a.registrations[id] = registeredClient{in.Name, origin, in.Redirects, now.Add(24 * time.Hour)}
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]any{
		"client_id": id, "client_id_issued_at": now.Unix(), "client_name": in.Name,
		"redirect_uris": in.Redirects, "token_endpoint_auth_method": "none",
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
	})
}

func singleValues(v url.Values) bool {
	for _, values := range v {
		if len(values) != 1 {
			return false
		}
	}
	return true
}

func (a *mcpAuthorization) prepare(v url.Values, origin, session string, owner *ownerRecord) (string, consentRequest) {
	var empty consentRequest
	if owner == nil || !singleValues(v) || v.Get("response_type") != "code" ||
		v.Get("code_challenge_method") != "S256" || v.Get("state") == "" || len(v.Get("state")) > 512 {
		return "", empty
	}
	p := consentRequest{
		ClientID: v.Get("client_id"), Redirect: v.Get("redirect_uri"), Resource: v.Get("resource"),
		Scope: strings.Join(strings.Fields(v.Get("scope")), " "), Challenge: v.Get("code_challenge"), State: v.Get("state"),
		Session: session, Account: digest(string(owner.Salt)), Expires: time.Now().Add(5 * time.Minute),
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(p.Challenge)
	if err != nil || len(decoded) != sha256.Size || len(p.Challenge) != 43 || !validRedirectURI(p.Redirect, a.publicOrigin != "") ||
		!strings.HasPrefix(p.Resource, origin+"/") || !mcpResource(strings.TrimPrefix(p.Resource, origin)) {
		return "", empty
	}
	if p.Scope == "" {
		p.Scope = "mcp"
	}
	if !hasScope(p.Scope, "mcp") || len(p.Scope) > 48 {
		return "", empty
	}
	for _, s := range strings.Fields(p.Scope) {
		if s != "mcp" && s != "offline_access" && (s != "hooks" || !isLocalAdapterID(p.ClientID)) {
			return "", empty
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prune(time.Now())
	if len(a.pending) >= 64 {
		return "", empty
	}
	if isLocalAdapterID(p.ClientID) {
		u, _ := url.Parse(p.Redirect)
		if u.Hostname() != "127.0.0.1" || (u.Path != "/verblore/callback" && u.Path != "/ownmem/callback") {
			return "", empty
		}
		switch p.Resource {
		case origin + "/mcp":
			p.Name = "Codex"
		case origin + "/mcp/antigravity":
			p.Name = "Antigravity"
		default:
			return "", empty
		}
	} else {
		client, ok := a.registrations[p.ClientID]
		if !ok || client.Origin != origin || !slices.Contains(client.Redirects, p.Redirect) {
			return "", empty
		}
		p.Name = client.Name
	}
	id := randomID(24)
	a.pending[id] = p
	return id, p
}

func (a *mcpAuthorization) authorize(w http.ResponseWriter, r *http.Request, origin, session string, owner *ownerRecord) {
	if len(r.URL.RawQuery) > 4096 || !a.limiter.Allow() {
		authError(w, 400, "授权链接无效或请求过多，请从客户端重试")
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		authError(w, 400, "授权链接格式错误")
		return
	}
	id, p := a.prepare(q, origin, session, owner)
	if id == "" {
		authError(w, 400, "授权请求无效或已过期，请从本机客户端重新连接")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	consentPage.Execute(w, map[string]any{
		"ID": id, "Name": p.Name, "Email": owner.Email, "Resource": p.Resource, "Callback": p.Redirect,
		"Hooks": hasScope(p.Scope, "hooks"), "Offline": hasScope(p.Scope, "offline_access"),
	})
}

func (a *mcpAuthorization) decide(w http.ResponseWriter, r *http.Request, origin, session string) {
	var in struct {
		ID            string   `json:"id"`
		Decision      string   `json:"decision"`
		Name          string   `json:"name"`
		AllowedSpaces []string `json:"allowed_spaces"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	if decode(w, r, &in) != nil || (in.Decision != "allow" && in.Decision != "deny") {
		authError(w, 400, "请选择允许或拒绝")
		return
	}
	name := strings.TrimSpace(in.Name)
	if in.Decision == "allow" && !validClientName(name) {
		authError(w, 400, "设备名称应为 1 至 64 个字符")
		return
	}
	spaces := append([]string(nil), defaultGrantSpaces...)
	if in.Decision == "allow" && len(in.AllowedSpaces) > 0 {
		norm, err := normalizeSpaceList(in.AllowedSpaces)
		if err != nil || len(norm) == 0 {
			authError(w, 400, "请至少选择一个有效的可见空间")
			return
		}
		spaces = norm
	}
	a.mu.Lock()
	a.prune(time.Now())
	p, ok := a.pending[in.ID]
	if !ok || p.Session != session || !strings.HasPrefix(p.Resource, origin+"/") {
		a.mu.Unlock()
		authError(w, 400, "授权请求已失效，请从客户端重新连接")
		return
	}
	delete(a.pending, in.ID)
	query := url.Values{"state": {p.State}, "iss": {origin}}
	if in.Decision == "allow" && len(a.codes) < 64 {
		code := "sk-verblore-code-" + randomID(32)
		p.Name, p.Session, p.AllowedSpaces, p.Expires = name, "", spaces, time.Now().Add(time.Minute)
		a.codes[digest(code)] = p
		query.Set("code", code)
	} else {
		query.Set("error", "access_denied")
	}
	a.mu.Unlock()
	respond(w, map[string]string{"redirect": p.Redirect + "?" + query.Encode()}, nil)
}

// Token issuance is the sole response that carries new client credentials.
// Codes are one-use, bound to the client, exact callback, resource and PKCE.
func (a *mcpAuthorization) token(w http.ResponseWriter, r *http.Request, origin string) {
	w.Header().Set("Pragma", "no-cache")
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if kind != "application/x-www-form-urlencoded" || r.ParseForm() != nil || !singleValues(r.PostForm) ||
		r.PostForm.Get("client_id") == "" || r.PostForm.Get("client_secret") != "" {
		authError(w, 400, "invalid_request")
		return
	}
	t, failure := a.exchange(r.PostForm, origin)
	if failure != "" {
		if failure == "server_error" {
			authError(w, 500, failure)
		} else {
			authError(w, 400, failure)
		}
		return
	}
	respond(w, t, nil)
}

func (a *mcpAuthorization) exchange(v url.Values, origin string) (oauthTokens, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.prune(now)
	clientID, resource := v.Get("client_id"), v.Get("resource")
	if !strings.HasPrefix(resource, origin+"/") || !mcpResource(strings.TrimPrefix(resource, origin)) {
		return oauthTokens{}, "invalid_target"
	}
	next := slices.DeleteFunc(slices.Clone(a.grants), func(g mcpGrant) bool { return now.Unix() >= g.Expires })
	var tokens oauthTokens
	switch v.Get("grant_type") {
	case "authorization_code":
		key := digest(v.Get("code"))
		p, ok := a.codes[key]
		verifier := v.Get("code_verifier")
		h := sha256.Sum256([]byte(verifier))
		if !ok || p.ClientID != clientID || p.Resource != resource || p.Redirect != v.Get("redirect_uri") ||
			!pkceVerifier.MatchString(verifier) || !matchesDigest(base64.RawURLEncoding.EncodeToString(h[:]), p.Challenge) {
			return oauthTokens{}, "invalid_grant"
		}
		delete(a.codes, key)
		if len(next) >= maxGrants {
			return oauthTokens{}, "server_error"
		}
		spaces := p.AllowedSpaces
		if len(spaces) == 0 {
			spaces = append([]string(nil), defaultGrantSpaces...)
		}
		g := mcpGrant{
			grantView: grantView{ID: randomID(16), Name: p.Name, Resource: resource, Scope: p.Scope, AllowedSpaces: spaces, Created: now.Unix()},
			ClientID:  clientID, Account: p.Account,
		}
		tokens = g.rotate(now)
		next = append(next, g)
	case "refresh_token":
		hash := digest(v.Get("refresh_token"))
		for i, g := range next {
			if !(g.ClientID == clientID || (isLocalAdapterID(g.ClientID) && isLocalAdapterID(clientID))) || g.Resource != resource {
				continue
			}
			if matchesDigest(hash, g.PreviousHash) {
				// Replay of the previous refresh credential invalidates its successor.
				if a.save(slices.Delete(next, i, i+1)) != nil {
					return oauthTokens{}, "server_error"
				}
				return oauthTokens{}, "invalid_grant"
			}
			if matchesDigest(hash, g.RefreshHash) {
				if scope := v.Get("scope"); scope != "" && scope != g.Scope {
					return oauthTokens{}, "invalid_scope"
				}
				tokens = next[i].rotate(now)
				break
			}
		}
		if tokens.Access == "" {
			return oauthTokens{}, "invalid_grant"
		}
	default:
		return oauthTokens{}, "unsupported_grant_type"
	}
	if a.save(next) != nil {
		return oauthTokens{}, "server_error"
	}
	return tokens, ""
}
