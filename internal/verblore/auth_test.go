package verblore

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// Existing handler tests exercise their business endpoint with an authenticated client.
func (s *Store) handler(base string) http.Handler {
	a, err := openAccess(s.cfg.dir)
	if err != nil {
		panic(err)
	}
	k, err := readAccessKey(filepath.Join(s.cfg.dir, "auth", "settings.json"))
	if err != nil {
		panic(err)
	}
	h := s.serverHandler(base, a)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+k)
		h.ServeHTTP(w, r)
	})
}

func authFixture(t *testing.T) (*Store, *accessControl, string) {
	t.Helper()
	s := testStore(t, nil)
	a, err := openAccess(s.cfg.dir)
	if err != nil {
		t.Fatal(err)
	}
	k, err := readAccessKey(filepath.Join(s.cfg.dir, "auth", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s, a, k
}
func authDo(h http.Handler, method, path, key, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, localBase+path, strings.NewReader(body))
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if method == "POST" {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", localBase)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAuthBoundaries(t *testing.T) {
	s, a, key := authFixture(t)
	h := s.serverHandler(localBase, a)
	for _, path := range []string{"/api/status", "/api/memories", "/api/attachments/id", "/api/files/id", "/api/settings", "/api/automation", "/api/insights", "/api/entities", "/api/handoffs/recent", "/api/hooks/context", "/api/clip", "/api/clip/handoffs", "/extension.zip", "/mcp", "/mcp/chatgpt", "/shell.tmpl", "/api/memories?access_token=" + key} {
		for _, method := range []string{"GET", "POST", "DELETE"} {
			if w := authDo(h, method, path, "", "", nil); w.Code != 401 || strings.Contains(w.Body.String(), key) {
				t.Fatalf("%s %s not protected (%d)", method, strings.Split(path, "?")[0], w.Code)
			}
		}
	}
	for _, p := range []string{"/", "/login.js", "/login.css", "/mark.svg", "/api/auth/status"} {
		if w := authDo(h, "GET", p, "", "", nil); w.Code != 200 || strings.Contains(w.Body.String(), key) {
			t.Fatalf("public %s %d", p, w.Code)
		}
	}
	for _, k := range []string{"", key + "X", key[:len(key)-1]} {
		if w := authDo(h, "POST", "/api/auth/register", k, "{}", nil); w.Code != 401 {
			t.Fatal(w.Code)
		}
	}
	if a.registered() {
		t.Fatal("created without access key")
	}
	if w := authDo(h, "GET", "/api/settings", key, "", nil); w.Code != 200 || strings.Contains(w.Body.String(), key) {
		t.Fatal("key authentication or masking failed")
	}
	r := httptest.NewRequest("GET", localBase+"/api/status", nil)
	r.Header.Add("Authorization", "Bearer "+key)
	r.Header.Add("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("ambiguous credentials")
	}
	r.Header.Set("Authorization", "Bearer "+key)
	r.Header.Set("Origin", "https://other.example")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin")
	}
}

func TestSingleOwnerAndSessions(t *testing.T) {
	s, a, key := authFixture(t)
	h := s.serverHandler(localBase, a)
	reg := "/api/auth/register"
	credentials := `{"email":"owner@example.org","password":"test-only-secret-121"}`
	for _, b := range []string{`{"email":"noemail","password":"12345678"}`, `{"email":"test@example.org","password":"short"}`, credentials + "{}"} {
		if w := authDo(h, "POST", reg, key, b, nil); w.Code != 400 {
			t.Fatal(w.Code)
		}
	}
	w := authDo(h, "POST", reg, key, credentials, nil)
	if w.Code != 200 || !a.registered() {
		t.Fatalf("registration failed: %d %s", w.Code, w.Body.String())
	}
	c := w.Result().Cookies()[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Value == key || c.Path != "/api" || c.MaxAge <= 0 {
		t.Fatal("unsafe cookie")
	}
	if w := authDo(h, "POST", reg, key, credentials, nil); w.Code != 409 {
		t.Fatal("duplicate", w.Code)
	}
	for _, p := range []string{"/", "/api/status", "/api/memories", "/api/settings"} {
		if w := authDo(h, "GET", p, "", "", c); w.Code != 200 || strings.Contains(w.Body.String(), key) {
			t.Fatalf("%s %d", p, w.Code)
		}
	}
	for _, p := range []string{"/mcp", "/mcp/codex", "/api/hooks/context", "/api/clip"} {
		if authDo(h, "POST", p, "", "{}", c).Code != 401 {
			t.Fatal("cookie accepted on machine endpoint", p)
		}
	}
	if authDo(h, "GET", "/api/status", "wrong", "", c).Code != 401 {
		t.Fatal("invalid header inherited cookie")
	}
	r := httptest.NewRequest("DELETE", localBase+"/api/memories/bad", nil)
	r.AddCookie(c)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("CSRF", w.Code)
	}
	if w := authDo(h, "POST", "/api/auth/logout", "", "{}", c); w.Code != 200 || w.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("logout")
	}
	if authDo(h, "GET", "/api/status", "", "", c).Code != 401 {
		t.Fatal("replayed session")
	}
	again, e := openAccess(s.cfg.dir)
	if e != nil {
		t.Fatal(e)
	}
	h = s.serverHandler(localBase, again)
	if w := authDo(h, "POST", reg, key, credentials, nil); w.Code != 409 {
		t.Fatal("restart reopened registration")
	}
	for _, val := range []string{strings.Replace(credentials, "owner", "other", 1), strings.Replace(credentials, "121", "123", 1)} {
		w = authDo(h, "POST", "/api/auth/login", "", val, nil)
		if w.Code != 401 || strings.Contains(w.Body.String(), "@example.org") {
			t.Fatal("incorrect credentials")
		}
	}
	w = authDo(h, "POST", "/api/auth/login", "", strings.Replace(credentials, "owner", "OWNER", 1), nil)
	if w.Code != 200 {
		t.Fatalf("login: %d", w.Code)
	}
	cc := w.Result().Cookies()[0]
	if cc.Value == c.Value {
		t.Fatal("session reused")
	}
	// Active browser session digests persist across service restarts/redeploys.
	restarted, err := openAccess(s.cfg.dir)
	if err != nil {
		t.Fatal(err)
	}
	if authDo(s.serverHandler(localBase, restarted), "GET", "/api/status", "", "", cc).Code != 200 {
		t.Fatal("valid session should survive restart")
	}
	again.sessions[sha256.Sum256([]byte(cc.Value))] = browserSession{strings.TrimPrefix(localBase, "http://"), time.Now().Add(-time.Second)}
	if authDo(h, "GET", "/api/status", "", "", cc).Code != 401 {
		t.Fatal("expired session")
	}
	raw, e := os.ReadFile(a.ownerPath)
	if e != nil || bytes.Contains(raw, []byte("test-only-secret")) || bytes.Contains(raw, []byte(key)) {
		t.Fatal("owner file")
	}
	snap := filepath.Join(t.TempDir(), "backup.sqlite")
	if e := s.backup(snap); e != nil {
		t.Fatal(e)
	}
	raw, e = os.ReadFile(snap)
	if e != nil || bytes.Contains(raw, []byte("owner@example.org")) || bytes.Contains(raw, []byte(key)) || bytes.Contains(raw, []byte("test-only-secret")) {
		t.Fatal("auth leaked into snapshot")
	}
	// Do not depend on how long the instrumented password checks took.
	again.limiter = rate.NewLimiter(0, 1)
	if authDo(h, "POST", "/api/auth/login", "", "{", nil).Code != 400 {
		t.Fatal("first attempt blocked")
	}
	if authDo(h, "POST", "/api/auth/login", "", "{}", nil).Code != 429 {
		t.Fatal("rate limit")
	}
}

func TestConcurrentRegistration(t *testing.T) {
	s, a, key := authFixture(t)
	h := s.serverHandler(localBase, a)
	var wg sync.WaitGroup
	outcomes := make(chan int, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body, _ := json.Marshal(map[string]string{"email": string(rune('a'+i)) + "@example.org", "password": "synthetic-owner"})
			outcomes <- authDo(h, "POST", "/api/auth/register", key, string(body), nil).Code
		}(i)
	}
	wg.Wait()
	close(outcomes)
	count := 0
	for code := range outcomes {
		if code == 200 {
			count++
		} else if code != 409 {
			t.Fatal(code)
		}
	}
	if count != 1 {
		t.Fatal("registered", count)
	}
	reread, err := openAccess(s.cfg.dir)
	if err != nil || reread.owner.Email != a.owner.Email {
		t.Fatal("wrong persisted owner")
	}
}

func TestAuthFailsClosed(t *testing.T) {
	for _, target := range []string{"settings.json", "account.json"} {
		s, _, _ := authFixture(t)
		path := filepath.Join(s.cfg.dir, "auth", target)
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := openAccess(s.cfg.dir); err == nil {
			t.Fatal("malformed credentials accepted", target)
		}
	}
	s, _, _ := authFixture(t)
	if err := os.Chmod(filepath.Join(s.cfg.dir, "auth", "settings.json"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := openAccess(s.cfg.dir); err == nil {
		t.Fatal("insecure permissions accepted")
	}
	for _, raw := range []string{"密码 sample-only-secret", "输入信息\n密码 demo1234.", "password example-test-value"} {
		if cleanTurn(Message{Role: "user", Text: raw}).Text != "" {
			t.Fatal("credential saved")
		}
	}
}
