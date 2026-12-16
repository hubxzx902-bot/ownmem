package verblore

import (
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	accessLifetime  = time.Hour
	refreshLifetime = 90 * 24 * time.Hour
	maxGrants       = 128
	grantFileLimit  = 256 << 10
)

// A grant belongs to the unique account of this data directory. Only this
// projection is visible to the browser, never the token digests or client ID.
type grantView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Resource string `json:"resource"`
	Scope    string `json:"scope"`
	Created  int64  `json:"created"`
	LastUsed int64  `json:"last_used"`
	Expires  int64  `json:"expires"`
}

type mcpGrant struct {
	grantView
	Account      string `json:"account"`
	ClientID     string `json:"client_id"`
	AccessHash   string `json:"access_sha256"`
	AccessUntil  int64  `json:"access_until"`
	RefreshHash  string `json:"refresh_sha256,omitempty"`
	PreviousHash string `json:"previous_sha256,omitempty"`
}

// Keep client authorizations outside the library, model settings and snapshots.
// Browser requests, unexchanged codes and new registrations are short lived.
type mcpAuthorization struct {
	mu            sync.Mutex
	path          string
	grants        []mcpGrant
	registrations map[string]registeredClient
	pending       map[string]consentRequest
	codes         map[string]consentRequest
	limiter       *rate.Limiter
	publicOrigin  string
	publicHost    string
}

func openMCPAuthorization(dir string, owner *ownerRecord) (*mcpAuthorization, error) {
	a := &mcpAuthorization{
		path:          filepath.Join(dir, "grants.json"),
		registrations: make(map[string]registeredClient),
		pending:       make(map[string]consentRequest),
		codes:         make(map[string]consentRequest),
		limiter:       rate.NewLimiter(rate.Every(time.Second), 30),
	}
	err := readPrivateLimit(a.path, &a.grants, grantFileLimit)
	if os.IsNotExist(err) {
		return a, nil
	}
	if err != nil || owner == nil || a.grants == nil || len(a.grants) > maxGrants {
		return nil, errors.New("MCP 授权文件或账户异常，请检查 auth/grants.json")
	}
	seen := make(map[string]bool)
	for _, g := range a.grants {
		u, err := url.Parse(g.Resource)
		if err != nil || !mcpResource(u.Path) || g.Account != digest(string(owner.Salt)) ||
			g.ID == "" || seen[g.ID] || g.ClientID == "" || len(g.AccessHash) != 64 ||
			g.AccessUntil <= 0 || g.Expires < g.AccessUntil ||
			(g.RefreshHash != "" && len(g.RefreshHash) != 64) {
			return nil, errors.New("MCP 授权与账户不匹配或记录损坏")
		}
		seen[g.ID] = true
	}
	return a, nil
}

// All mutation happens on a copy with mu held. Publish it only after the
// private file has been replaced, including for refresh and revocation.
func (a *mcpAuthorization) save(grants []mcpGrant) error {
	if err := writePrivate(a.path, grants, true); err != nil {
		return errors.New("保存 MCP 授权失败，请检查认证目录权限")
	}
	a.grants = grants
	return nil
}

func (a *mcpAuthorization) list() []grantView {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now().Unix()
	out := []grantView{}
	for i := len(a.grants) - 1; i >= 0; i-- {
		if g := a.grants[i]; g.Expires > now {
			out = append(out, g.grantView)
		}
	}
	return out
}

func (a *mcpAuthorization) revoke(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, g := range a.grants {
		if g.ID == id {
			return a.save(slices.Delete(slices.Clone(a.grants), i, i+1))
		}
	}
	return os.ErrNotExist
}

func randomID(n int) string {
	return base64.RawURLEncoding.EncodeToString(randomSecret(n))
}

type oauthTokens struct {
	Access    string `json:"access_token"`
	Type      string `json:"token_type"`
	ExpiresIn int64  `json:"expires_in"`
	Refresh   string `json:"refresh_token,omitempty"`
	Scope     string `json:"scope"`
}

func (g *mcpGrant) rotate(now time.Time) oauthTokens {
	t := oauthTokens{Access: "sk-verblore-at-" + randomID(32), Type: "Bearer", ExpiresIn: int64(accessLifetime / time.Second), Scope: g.Scope}
	g.AccessHash = digest(t.Access)
	g.AccessUntil = now.Add(accessLifetime).Unix()
	g.Expires = g.AccessUntil
	if hasScope(g.Scope, "offline_access") {
		t.Refresh = "sk-verblore-rt-" + randomID(32)
		g.PreviousHash, g.RefreshHash = g.RefreshHash, digest(t.Refresh)
		g.Expires = now.Add(refreshLifetime).Unix()
	}
	return t
}

func matchesDigest(hash, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(hash), []byte(want)) == 1
}

func hasAccessTokenPrefix(raw string) bool {
	return strings.HasPrefix(raw, "sk-verblore-at-") || strings.HasPrefix(raw, "sk-ownmem-at-")
}

func hasRefreshTokenPrefix(raw string) bool {
	return strings.HasPrefix(raw, "sk-verblore-rt-") || strings.HasPrefix(raw, "sk-ownmem-rt-")
}

func isWorkerEndpoint(path string) bool {
	return path == "/api/knowledge/worker/claim" || path == "/api/knowledge/worker/complete" || path == "/api/knowledge/worker/fail"
}

func (a *mcpAuthorization) authorized(r *http.Request) bool {
	path := r.URL.Path
	if r.Method != http.MethodPost || (!mcpResource(path) && path != "/api/hooks/context" && path != "/api/sync/session" && path != "/api/resume" && !isWorkerEndpoint(path)) {
		return false
	}
	raw := bearerToken(r)
	if !hasAccessTokenPrefix(raw) {
		return false
	}
	hash := digest(raw)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now().Unix()
	for i, g := range a.grants {
		if !matchesDigest(hash, g.AccessHash) || now >= g.AccessUntil || now >= g.Expires {
			continue
		}
		origin := requestOriginFor(r, a.publicOrigin, a.publicHost)
		if path == "/api/hooks/context" || path == "/api/sync/session" || path == "/api/resume" || isWorkerEndpoint(path) {
			if !hasScope(g.Scope, "hooks") || (g.Resource != origin+"/mcp" && g.Resource != origin+"/mcp/antigravity") {
				return false
			}
		} else if g.Resource != origin+path {
			return false
		}
		// Last access is informational. Avoid rewriting the file on every
		// request, and never make the Hook wait for disk persistence.
		if path != "/api/hooks/context" && (g.LastUsed == 0 || now/300 != g.LastUsed/300) {
			next := slices.Clone(a.grants)
			next[i].LastUsed = now
			_ = a.save(next)
		}
		a.grants[i].LastUsed = now
		return true
	}
	return false
}
