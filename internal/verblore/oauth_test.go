package verblore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testCallback = "http://127.0.0.1:53491/callback"
	testOwner    = `{"email":"reader@example.org","password":"test-password"}`
)

type grantFixture struct {
	store          *Store
	auth           *accessControl
	h              http.Handler
	admin          string
	cookie, static *http.Cookie
}

func newGrantFixture(t *testing.T) grantFixture {
	t.Helper()
	s, a, key := authFixture(t)
	h := s.serverHandler(localBase, a)
	w := authDo(h, "POST", "/api/auth/register", key, testOwner, nil)
	if w.Code != 200 {
		t.Fatal("test account registration", w.Code)
	}
	c := w.Result().Cookies()
	return grantFixture{s, a, h, key, c[0], c[1]}
}

func registerMCP(t *testing.T, h http.Handler, callback string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"client_name": "Laptop <img src=x>", "redirect_uris": []string{callback}, "token_endpoint_auth_method": "none"})
	w := authDo(h, "POST", "/oauth/register", "", string(body), nil)
	var out struct {
		ID string `json:"client_id"`
	}
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.ID == "" || strings.Contains(w.Body.String(), "client_secret") {
		t.Fatal("unexpected public registration", w.Code)
	}
	return out.ID
}

func grantParams(clientID, resource, verifier string) url.Values {
	s := sha256.Sum256([]byte(verifier))
	return url.Values{"client_id": {clientID}, "resource": {resource}, "redirect_uri": {testCallback},
		"scope": {"mcp offline_access"}, "state": {"opaque-state"}, "response_type": {"code"},
		"code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(s[:])}}
}

func consentBody(t *testing.T, h http.Handler, c *http.Cookie, v url.Values) string {
	t.Helper()
	w := authDo(h, "GET", authorizePath+"?"+v.Encode(), "", "", c)
	match := regexp.MustCompile(`data-id="([a-zA-Z0-9_-]+)"`).FindStringSubmatch(w.Body.String())
	if w.Code != 200 || match == nil || strings.Contains(w.Body.String(), "<img src=x>") {
		t.Fatal("missing or unsafe consent page", w.Code)
	}
	return `{"id":"` + match[1] + `","name":"Test client","decision":"allow"}`
}

func giveConsent(t *testing.T, h http.Handler, c *http.Cookie, body string) string {
	t.Helper()
	w := authDo(h, "POST", authorizePath, "", body, c)
	var out struct{ Redirect string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatal("decision", w.Code)
	}
	u, err := url.Parse(out.Redirect)
	if err != nil || u.Query().Get("iss") != localBase || u.Query().Get("state") != "opaque-state" ||
		u.Query().Get("code") == "" || u.Query().Has("access_token") || u.Query().Has("refresh_token") {
		t.Fatal("invalid code redirect")
	}
	return u.Query().Get("code")
}

func tokenForm(v url.Values, code, verifier string) url.Values {
	return url.Values{"client_id": {v.Get("client_id")}, "resource": {v.Get("resource")}, "redirect_uri": {v.Get("redirect_uri")},
		"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}}
}

func oauthPost(h http.Handler, v url.Values) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", localBase+"/oauth/token", strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(w, r)
	return w
}

func getTokens(t *testing.T, h http.Handler, v url.Values) oauthTokens {
	t.Helper()
	w := oauthPost(h, v)
	var tokens oauthTokens
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &tokens) != nil ||
		tokens.Type != "Bearer" || len(tokens.Access) < 43 || tokens.ExpiresIn <= 0 {
		t.Fatal("issue tokens", w.Code)
	}
	return tokens
}

func issueTokens(t *testing.T, f grantFixture, v url.Values, verifier string) oauthTokens {
	t.Helper()
	body := consentBody(t, f.h, f.cookie, v)
	code := giveConsent(t, f.h, f.cookie, body)
	return getTokens(t, f.h, tokenForm(v, code, verifier))
}

func mcpStatus(h http.Handler, path, token string) int {
	r := httptest.NewRequest("POST", localBase+path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func revokeGrant(h http.Handler, id string, c *http.Cookie, origin string) int {
	r := httptest.NewRequest("DELETE", localBase+"/api/auth/grants/"+id, nil)
	r.Header.Set("Origin", origin)
	r.AddCookie(c)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func TestOAuthDiscoveryAndConsentBoundary(t *testing.T) {
	f := newGrantFixture(t)
	if f.cookie.Path != "/api" || f.static.Path != "/" || f.cookie.Value == f.static.Value || !f.static.HttpOnly {
		t.Fatal("browser credential paths")
	}
	for _, path := range []string{"/", "/app.js", "/authorize.js", "/export-prompt.txt"} {
		if authDo(f.h, "GET", path, "", "", f.static).Code != 200 {
			t.Fatal("static marker rejected", path)
		}
	}
	for _, path := range []string{"/api/auth/grants", "/api/status", "/api/settings", "/api/memories", "/api/attachments/demo"} {
		if authDo(f.h, "GET", path, "", "", f.static).Code != 401 {
			t.Fatal("static marker gained API access", path)
		}
	}
	for _, path := range []string{"/mcp", "/mcp/antigravity", "/mcp/gemini"} {
		w := authDo(f.h, "POST", path, "", "{}", f.cookie)
		meta := "/.well-known/oauth-protected-resource" + path
		if w.Code != 401 || !strings.Contains(w.Header().Get("WWW-Authenticate"), localBase+meta) {
			t.Fatal("missing OAuth challenge", path)
		}
		w = authDo(f.h, "GET", meta, "", "", nil)
		if w.Code != 200 || !strings.Contains(w.Body.String(), localBase+path) {
			t.Fatal("wrong metadata", path)
		}
	}
	meta := authDo(f.h, "GET", "/.well-known/oauth-authorization-server", "", "", nil)
	if meta.Code != 200 || !strings.Contains(meta.Body.String(), localBase+authorizePath) || !strings.Contains(meta.Body.String(), "S256") {
		t.Fatal("discovery")
	}
	for _, bad := range []string{"https://example.org/return", "http://localhost.example.org:5000/callback", "http://127.0.0.1:5000/api", "http://127.0.0.1:5000/api/x", "http://127.0.0.1:5000/./api", "http://127.0.0.1:5000/x/../api", "http://127.0.0.1:5000/%61pi", "http://user@localhost:5000/cb", testCallback + "?code=x", testCallback + "#x", "http://127.0.0.1:80/callback"} {
		b, _ := json.Marshal(map[string]any{"redirect_uris": []string{bad}})
		if authDo(f.h, "POST", "/oauth/register", "", string(b), nil).Code != 400 {
			t.Fatal("accepted redirect", bad)
		}
	}
	id := registerMCP(t, f.h, testCallback)
	verifier := randomID(32)
	v := grantParams(id, localBase+"/mcp", verifier)
	path := authorizePath + "?" + v.Encode()
	if w := authDo(f.h, "GET", path, "", "", nil); !strings.Contains(w.Body.String(), "login.js") || strings.Contains(w.Body.String(), "reader@example.org") {
		t.Fatal("anonymous consent page")
	}
	for _, key := range []string{f.admin, "invalid"} {
		if authDo(f.h, "GET", path, key, "", f.cookie).Code != 401 || authDo(f.h, "GET", "/api/auth/grants", key, "", nil).Code != 401 {
			t.Fatal("Bearer gained consent or device management")
		}
	}
	for key, value := range map[string]string{"client_id": "unknown", "scope": "mcp hooks", "redirect_uri": "http://127.0.0.1:53492/callback", "code_challenge_method": "plain", "code_challenge": "bad", "state": "", "resource": "http://localhost:17836/mcp", "response_type": "token"} {
		old := v.Get(key)
		v.Set(key, value)
		if authDo(f.h, "GET", authorizePath+"?"+v.Encode(), "", "", f.cookie).Code != 400 {
			t.Fatal("accepted invalid", key)
		}
		v.Set(key, old)
	}
	body := consentBody(t, f.h, f.cookie, v)
	other := authDo(f.h, "POST", "/api/auth/login", "", testOwner, nil).Result().Cookies()[0]
	if authDo(f.h, "POST", authorizePath, "", body, other).Code != 400 {
		t.Fatal("consent crossed sessions")
	}
	if authDo(f.h, "POST", authorizePath, "", body, nil).Code != 401 {
		t.Fatal("anonymous consent")
	}
	req := httptest.NewRequest("POST", localBase+authorizePath, strings.NewReader(body))
	req.AddCookie(f.cookie)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatal("consent without Origin")
	}
	code := giveConsent(t, f.h, f.cookie, body)
	if authDo(f.h, "POST", authorizePath, "", body, f.cookie).Code != 400 {
		t.Fatal("repeated consent")
	}
	form := tokenForm(v, code, verifier)
	for k, value := range map[string]string{"code_verifier": randomID(32), "client_id": localAdapterID, "redirect_uri": testCallback + "2", "resource": localBase + "/mcp/other", "code": randomID(32)} {
		old := form.Get(k)
		form.Set(k, value)
		if oauthPost(f.h, form).Code != 400 {
			t.Fatal("accepted mismatched", k)
		}
		form.Set(k, old)
	}
	form.Add("resource", localBase+"/mcp")
	if oauthPost(f.h, form).Code != 400 {
		t.Fatal("duplicate resource")
	}
	form.Set("resource", localBase+"/mcp")
	var wg sync.WaitGroup
	results := make(chan int, 8)
	for range cap(results) {
		wg.Go(func() { results <- oauthPost(f.h, form).Code })
	}
	wg.Wait()
	close(results)
	success := 0
	for rc := range results {
		if rc == 200 {
			success++
		} else if rc != 400 {
			t.Fatal("token status", rc)
		}
	}
	if success != 1 || len(f.auth.oauth.list()) != 1 {
		t.Fatal("authorization code was not single use")
	}
}

func TestOAuthGrantLifecycle(t *testing.T) {
	f := newGrantFixture(t)
	client := registerMCP(t, f.h, testCallback)
	verifier := randomID(32)
	v := grantParams(client, localBase+"/mcp", verifier)
	one := issueTokens(t, f, v, verifier)
	two := issueTokens(t, f, v, verifier)
	if one.Access == two.Access || one.Refresh == two.Refresh || one.Refresh == "" || one.Access == f.admin {
		t.Fatal("independent random credentials required")
	}
	if mcpStatus(f.h, "/mcp", one.Access) != 200 || mcpStatus(f.h, "/mcp", one.Refresh) != 401 {
		t.Fatal("token type")
	}
	for _, path := range []string{"/api/auth/grants", "/api/clip", "/api/hooks/context", "/api/automation", "/api/settings", "/api/memories", "/mcp/codex", "/mcp/antigravity"} {
		if authDo(f.h, "POST", path, one.Access, "{}", f.cookie).Code != 401 || authDo(f.h, "GET", path, one.Access, "", f.cookie).Code != 401 {
			t.Fatal("token escaped resource", path)
		}
	}
	view := authDo(f.h, "GET", "/api/auth/grants", "", "", f.cookie)
	var grants []grantView
	if json.Unmarshal(view.Body.Bytes(), &grants) != nil || len(grants) != 2 || grants[1].LastUsed == 0 || grants[0].LastUsed != 0 {
		t.Fatal("incorrect grant history")
	}
	raw, err := os.ReadFile(f.auth.oauth.path)
	st, _ := os.Stat(f.auth.oauth.path)
	if err != nil || st.Mode().Perm() != 0600 || !bytes.Contains(raw, []byte(digest(one.Access))) || strings.Contains(view.Body.String(), "sha256") {
		t.Fatal("grant persistence")
	}
	snap := filepath.Join(t.TempDir(), "copy.sqlite")
	if err := f.store.backup(snap); err != nil {
		t.Fatal(err)
	}
	db, err := os.ReadFile(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{one.Access, one.Refresh, two.Access, two.Refresh, f.admin} {
		if bytes.Contains(raw, []byte(secret)) || strings.Contains(view.Body.String(), secret) || bytes.Contains(db, []byte(secret)) ||
			bytes.Contains(db, []byte(digest(secret))) || strings.Contains(view.Body.String(), digest(secret)) {
			t.Fatal("credential leak")
		}
	}
	if revokeGrant(f.h, grants[1].ID, f.cookie, "") != 403 || revokeGrant(f.h, grants[1].ID, f.static, localBase) != 401 {
		t.Fatal("unauthorized revoke")
	}
	if revokeGrant(f.h, grants[1].ID, f.cookie, localBase) != 200 || mcpStatus(f.h, "/mcp", one.Access) != 401 || mcpStatus(f.h, "/mcp", two.Access) != 200 {
		t.Fatal("independent revocation")
	}
	reopened, err := openAccess(f.store.cfg.dir)
	if err != nil {
		t.Fatal(err)
	}
	h := f.store.serverHandler(localBase, reopened)
	if mcpStatus(h, "/mcp", one.Access) != 401 || mcpStatus(h, "/mcp", two.Access) != 200 || authDo(h, "GET", "/api/auth/grants", "", "", f.cookie).Code != 200 {
		t.Fatal("restart lost revocation or valid browser login")
	}
	form := url.Values{"client_id": {client}, "grant_type": {"refresh_token"}, "resource": {localBase + "/mcp"}, "refresh_token": {one.Refresh}}
	if oauthPost(h, form).Code != 400 {
		t.Fatal("refreshed revoked token")
	}
	form.Set("refresh_token", two.Refresh)
	reopened.oauth.grants[0].AccessUntil = time.Now().Unix() - 1
	if mcpStatus(h, "/mcp", two.Access) != 401 {
		t.Fatal("expired access token")
	}
	for k, val := range map[string]string{"client_id": "other", "resource": localBase + "/mcp/gemini", "scope": "mcp hooks offline_access"} {
		old := form.Get(k)
		form.Set(k, val)
		if oauthPost(h, form).Code != 400 {
			t.Fatal("invalid renewal", k)
		}
		form.Set(k, old)
	}
	renewed := getTokens(t, h, form)
	if renewed.Refresh == two.Refresh || renewed.Access == two.Access || mcpStatus(h, "/mcp", renewed.Access) != 200 || mcpStatus(h, "/mcp", two.Access) != 401 {
		t.Fatal("rotation")
	}
	if oauthPost(h, form).Code != 400 || mcpStatus(h, "/mcp", renewed.Access) != 401 {
		t.Fatal("refresh replay")
	}
	if _, err := openAccess(f.store.cfg.dir); err != nil {
		t.Fatal("empty grant set", err)
	}
}

func TestAdapterConcurrentRefresh(t *testing.T) {
	f := newGrantFixture(t)
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("VERBLORE_ACCESS_FILE", "")
	ts := httptest.NewServer(f.h)
	defer ts.Close()
	u, _ := url.Parse(ts.URL)
	port, _ := strconv.Atoi(u.Port())
	a, err := adapterFor("codex", port)
	if err != nil {
		t.Fatal(err)
	}
	if !under(root, a.path) || a.directory(true) != nil {
		t.Fatal("isolated credential cache")
	}
	v := grantParams(localAdapterID, localBase+"/mcp", randomID(32))
	v.Set("redirect_uri", testCallback[:strings.LastIndex(testCallback, "/")]+"/verblore/callback")
	v.Set("scope", "mcp hooks offline_access")
	verifier := randomID(32)
	hash := sha256.Sum256([]byte(verifier))
	v.Set("code_challenge", base64.RawURLEncoding.EncodeToString(hash[:]))
	tokens := issueTokens(t, f, v, verifier)
	// Emulate a test client moving its clock to the renewal window.
	f.auth.oauth.grants[0].Resource = a.resource
	if err := writePrivate(a.path, adapterCredentials{a.resource, tokens.Access, tokens.Refresh, 1}, true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	results := make(chan string, 16)
	var wg sync.WaitGroup
	for range cap(results) {
		wg.Go(func() {
			key, err := clientKey(ctx, root, "codex", port)
			if err != nil {
				t.Error(err)
			}
			results <- key
		})
	}
	wg.Wait()
	close(results)
	current, err := a.read()
	if err != nil || current.Refresh == tokens.Refresh {
		t.Fatal("no renewal")
	}
	for key := range results {
		if key == "" || key != current.Access {
			t.Fatal("concurrent rotation lost a credential")
		}
	}
	ok, err := a.connected(ctx)
	if !ok || err != nil {
		t.Fatal("adapter not connected", err)
	}
	if _, err := clientKey(ctx, root, "antigravity", port); !os.IsNotExist(err) {
		t.Fatal("platforms shared credential")
	}
	if err := os.Chmod(a.path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.read(); err == nil {
		t.Fatal("accepted public client credential file")
	}
}

func TestOAuthTimeoutsAndPrivateFiles(t *testing.T) {
	f := newGrantFixture(t)
	client := registerMCP(t, f.h, testCallback)
	verifier := randomID(32)
	v := grantParams(client, localBase+"/mcp", verifier)
	past := time.Now().Add(-time.Second)
	request := consentBody(t, f.h, f.cookie, v)
	for id, p := range f.auth.oauth.pending {
		p.Expires = past
		f.auth.oauth.pending[id] = p
	}
	if authDo(f.h, "POST", authorizePath, "", request, f.cookie).Code != 400 {
		t.Fatal("expired consent")
	}
	code := giveConsent(t, f.h, f.cookie, consentBody(t, f.h, f.cookie, v))
	p := f.auth.oauth.codes[digest(code)]
	p.Expires = past
	f.auth.oauth.codes[digest(code)] = p
	if oauthPost(f.h, tokenForm(v, code, verifier)).Code != 400 {
		t.Fatal("expired authorization code")
	}
	v.Set("scope", "mcp")
	session := issueTokens(t, f, v, verifier)
	if session.Refresh != "" {
		t.Fatal("refresh credential without offline consent")
	}
	f.auth.oauth.grants[0].Expires = past.Unix()
	if len(f.auth.oauth.list()) != 0 || mcpStatus(f.h, "/mcp", session.Access) != 401 {
		t.Fatal("expired grant")
	}

	v.Set("scope", "mcp offline_access")
	current := issueTokens(t, f, v, verifier)
	id := f.auth.oauth.list()[0].ID
	original := f.auth.oauth.path
	f.auth.oauth.path = t.TempDir()
	if revokeGrant(f.h, id, f.cookie, localBase) != 500 || mcpStatus(f.h, "/mcp", current.Access) != 200 {
		t.Fatal("failed persistence silently changed active grant")
	}
	f.auth.oauth.path = original
	if err := os.Chmod(original, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := openAccess(f.store.cfg.dir); err == nil {
		t.Fatal("world-readable grant file")
	}
	if err := os.Chmod(original, 0600); err != nil {
		t.Fatal(err)
	}
	other := newGrantFixture(t)
	raw, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other.auth.oauth.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openAccess(other.store.cfg.dir); err == nil {
		t.Fatal("grants accepted under a different account")
	}
	if err := os.WriteFile(original, []byte("bad json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openAccess(f.store.cfg.dir); err == nil {
		t.Fatal("malformed grant file")
	}
}

func TestAdapterRefusesSymlink(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	a, err := adapterFor("codex", 18743)
	if err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	conf, _ := os.UserConfigDir()
	if err := os.MkdirAll(conf, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(conf, "Verblore")); err != nil {
		t.Fatal(err)
	}
	if err := a.directory(true); err == nil {
		t.Fatal("accepted a redirected credential directory")
	}
	entries, err := os.ReadDir(target)
	if err != nil || len(entries) > 0 {
		t.Fatal("wrote through credential link")
	}
}

func TestLegacyOwnmemAuthCompat(t *testing.T) {
	f := newGrantFixture(t)
	// Legacy session cookie name should still validate an active session.
	req := httptest.NewRequest(http.MethodGet, localBase+"/api/status", nil)
	req.Host = "127.0.0.1:17836"
	req.AddCookie(&http.Cookie{Name: legacySessionCookie, Value: f.cookie.Value})
	if !f.auth.session(req, false) {
		t.Fatal("legacy ownmem_session cookie was not accepted")
	}

	// Legacy client_id (ownmem-stdio) + /ownmem/callback should be authorized and refreshable by verblore-stdio.
	verifier := randomID(32)
	v := grantParams(legacyAdapterID, localBase+"/mcp", verifier)
	v.Set("redirect_uri", testCallback[:strings.LastIndex(testCallback, "/")]+"/ownmem/callback")
	v.Set("scope", "mcp hooks offline_access")
	code := giveConsent(t, f.h, f.cookie, consentBody(t, f.h, f.cookie, v))
	tok := getTokens(t, f.h, tokenForm(v, code, verifier))
	if !hasAccessTokenPrefix(tok.Access) || !hasRefreshTokenPrefix(tok.Refresh) {
		t.Fatalf("unexpected legacy tokens: %+v", tok)
	}
	// Refreshing a legacy ownmem-stdio grant with the new verblore-stdio client_id must succeed.
	refForm := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {localAdapterID},
		"resource":      {localBase + "/mcp"},
		"refresh_token": {tok.Refresh},
	}
	res := oauthPost(f.h, refForm)
	if res.Code != 200 {
		t.Fatalf("cross-version refresh failed status=%d body=%s", res.Code, res.Body.String())
	}

	// Legacy Ownmem adapter credential directory should be read as fallback.
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	a, err := adapterFor("codex", 18744)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPrivateAdapterDir(a.legacyPath, true); err != nil {
		t.Fatal(err)
	}
	legacyCreds := adapterCredentials{
		Resource: a.resource,
		Access:   "sk-ownmem-at-" + randomID(32),
		Refresh:  "sk-ownmem-rt-" + randomID(32),
		Expires:  time.Now().Add(time.Hour).Unix(),
	}
	if err := writePrivate(a.legacyPath, legacyCreds, true); err != nil {
		t.Fatal(err)
	}
	got, err := a.read()
	if err != nil || got.Access != legacyCreds.Access {
		t.Fatalf("expected fallback read of legacy credentials, got err=%v creds=%+v", err, got)
	}
}
