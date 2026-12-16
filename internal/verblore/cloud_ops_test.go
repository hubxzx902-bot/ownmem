package verblore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPerIPLoginRateLimitAndHSTS(t *testing.T) {
	s, a, key := authFixture(t)
	const pub = "https://mem.example.com"
	if err := a.setPublicURL(pub); err != nil {
		t.Fatal(err)
	}
	h := s.serverHandler(pub, a)

	req := func(method, path, remoteAddr, realIP, authKey, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, pub+path, strings.NewReader(body))
		r.RemoteAddr = remoteAddr
		if realIP != "" {
			r.Header.Set("X-Real-IP", realIP)
		}
		if authKey != "" {
			r.Header.Set("Authorization", "Bearer "+authKey)
		}
		if method == http.MethodPost {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", pub)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	creds := `{"email":"owner@example.org","password":"cloud-ops-secret-123"}`
	w := req(http.MethodPost, "/api/auth/register", "172.18.0.2:41000", "198.51.100.7", key, creds)
	if w.Code != http.StatusOK {
		t.Fatalf("register failed: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Strict-Transport-Security"), "max-age=") {
		t.Fatalf("expected HSTS header on HTTPS response, got %q", w.Header().Get("Strict-Transport-Security"))
	}

	// Plain local HTTP request must not emit HSTS.
	localReq := httptest.NewRequest(http.MethodGet, localBase+"/api/auth/status", nil)
	localW := httptest.NewRecorder()
	h.ServeHTTP(localW, localReq)
	if localW.Header().Get("Strict-Transport-Security") != "" {
		t.Fatalf("unexpected HSTS on HTTP: %q", localW.Header().Get("Strict-Transport-Security"))
	}

	// Attacker IP behind trusted Caddy proxy exhausts its own bucket (burst 8).
	badCreds := `{"email":"owner@example.org","password":"wrong-password-999"}`
	got429 := false
	for i := 0; i < 12; i++ {
		res := req(http.MethodPost, "/api/auth/login", "172.18.0.2:41001", "203.0.113.10", "", badCreds)
		if res.Code == http.StatusTooManyRequests {
			got429 = true
			break
		}
		if res.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d unexpected status %d", i, res.Code)
		}
	}
	if !got429 {
		t.Fatal("expected attacker IP to hit 429")
	}

	// Owner from a different IP behind Caddy must still be able to log in cleanly.
	ownerRes := req(http.MethodPost, "/api/auth/login", "172.18.0.2:41002", "198.51.100.7", "", creds)
	if ownerRes.Code != http.StatusOK {
		t.Fatalf("owner locked out by attacker IP: %d %s", ownerRes.Code, ownerRes.Body.String())
	}

	// Direct non-private peer cannot bypass rate limit by rotating spoofed X-Real-IP headers.
	spoof429 := false
	for i := 0; i < 12; i++ {
		fakeIP := "198.51.100." + string(rune('1'+i%9))
		res := req(http.MethodPost, "/api/auth/login", "203.0.113.99:50000", fakeIP, "", badCreds)
		if res.Code == http.StatusTooManyRequests {
			spoof429 = true
			break
		}
	}
	if !spoof429 {
		t.Fatal("direct public peer bypassed rate limit via spoofed X-Real-IP")
	}
}

func TestHealthzBoundary(t *testing.T) {
	s, a, _ := authFixture(t)
	const pub = "https://mem.example.com"
	if err := a.setPublicURL(pub); err != nil {
		t.Fatal(err)
	}
	h := s.serverHandler(pub, a)

	// Direct loopback probe (used by /verblore -healthcheck inside container) succeeds.
	r := httptest.NewRequest(http.MethodGet, localBase+"/healthz", nil)
	r.RemoteAddr = "127.0.0.1:54321"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("loopback /healthz failed: %d %s", w.Code, w.Body.String())
	}
	var body map[string]bool
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !body["ok"] {
		t.Fatalf("unexpected /healthz body: %s", w.Body.String())
	}

	// Requests proxied via Caddy (private peer or X-Forwarded-For / X-Real-IP) must NOT bypass auth.
	cases := []struct {
		name       string
		url        string
		remoteAddr string
		xff        string
		realIP     string
	}{
		{"caddy_private_peer", pub + "/healthz", "172.18.0.3:50001", "", ""},
		{"caddy_with_real_ip", pub + "/healthz", "172.18.0.3:50002", "", "203.0.113.5"},
		{"loopback_with_xff", localBase + "/healthz", "127.0.0.1:50003", "203.0.113.5", ""},
		{"public_peer", pub + "/healthz", "203.0.113.5:50004", "", ""},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		req.RemoteAddr = tc.remoteAddr
		if tc.xff != "" {
			req.Header.Set("X-Forwarded-For", tc.xff)
		}
		if tc.realIP != "" {
			req.Header.Set("X-Real-IP", tc.realIP)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: expected 401, got %d", tc.name, rec.Code)
		}
	}
}

func TestScheduledPlaintextBackup(t *testing.T) {
	s, a, key := authFixture(t)
	const secretText = "云端定时明文备份验证条目"
	if _, err := s.capture(Capture{
		Title:   "备份测试",
		Project: "Verblore",
		Kind:    "开发",
		Source:  "手动保存",
		Text:    secretText,
	}); err != nil {
		t.Fatal(err)
	}
	// Register an account to confirm auth material never leaks into scheduled snapshots.
	h := s.serverHandler(localBase, a)
	if w := authDo(h, http.MethodPost, "/api/auth/register", key, `{"email":"backup-owner@example.org","password":"backup-secret-password"}`, nil); w.Code != http.StatusOK {
		t.Fatalf("register: %d", w.Code)
	}

	cfg := BackupConfig{Interval: 24 * time.Hour, Keep: 2}
	norm, err := s.normalizeBackupConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.setBackupConfig(norm)

	if !s.backupDue(norm, time.Now()) {
		t.Fatal("expected initial backup to be due")
	}

	var paths []string
	for i := 0; i < 4; i++ {
		p, err := s.runScheduledBackup(context.Background(), norm)
		if err != nil {
			t.Fatalf("backup %d failed: %v", i, err)
		}
		// Ensure strictly increasing mod times for deterministic pruning.
		ts := time.Now().Add(time.Duration(i-4) * time.Minute)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}

	// Re-run prune after adjusting mtimes so latest 2 are kept deterministically.
	s.pruneBackups(norm.Dir, norm.Keep)
	entries, err := listBackupEntries(norm.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 rolling backups, got %d", len(entries))
	}
	dirInfo, err := os.Lstat(norm.Dir)
	if err != nil || dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("expected backup dir 0700, got %v %v", dirInfo, err)
	}
	fileInfo, err := os.Lstat(entries[0].path)
	if err != nil || fileInfo.Mode().Perm() != 0600 {
		t.Fatalf("expected backup file 0600, got %v %v", fileInfo, err)
	}

	// Verify plaintext readability directly with standard SQLite (no decryption needed).
	snapDB, err := sql.Open("sqlite", entries[0].path)
	if err != nil {
		t.Fatal(err)
	}
	defer snapDB.Close()
	var bodyBytes []byte
	if err := snapDB.QueryRow("SELECT body FROM memories WHERE title=?", "备份测试").Scan(&bodyBytes); err != nil {
		t.Fatalf("read plaintext backup failed: %v", err)
	}
	if !strings.Contains(string(bodyBytes), secretText) {
		t.Fatalf("expected plaintext memory in backup, got %s", string(bodyBytes))
	}

	// Verify no auth credentials leaked into the plaintext snapshot.
	rawSnap, err := os.ReadFile(entries[0].path)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{key, "backup-owner@example.org", "backup-secret-password"} {
		if bytes.Contains(rawSnap, []byte(forbidden)) {
			t.Fatalf("sensitive auth material %q leaked into snapshot", forbidden)
		}
	}

	// Verify health API exposes accurate backup status.
	health, err := s.memoryHealth(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !health.Enabled || health.Count != 2 || health.Keep != 2 || health.IntervalHours != 24 || health.LastAt == "" || health.LastBytes <= 0 || health.LastError != "" {
		t.Fatalf("unexpected backup health: %+v", health.BackupStatus)
	}

	// Recent backup should not be due yet; once aged past interval, it becomes due.
	if s.backupDue(norm, time.Now()) {
		t.Fatal("fresh backup should not be immediately due")
	}
	oldTime := time.Now().Add(-25 * time.Hour)
	for _, entry := range entries {
		if err := os.Chtimes(entry.path, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
	if !s.backupDue(norm, time.Now()) {
		t.Fatal("aged backup should be due")
	}

	// Symlink backup directory must be refused.
	targetDir := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "link-backups")
	if err := os.Symlink(targetDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, err := s.runScheduledBackup(context.Background(), BackupConfig{Dir: linkDir, Interval: time.Hour, Keep: 2}); err == nil {
		t.Fatal("expected symlink backup dir to be rejected")
	}
}
