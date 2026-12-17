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
	accessLifetime    = time.Hour
	refreshLifetime   = 90 * 24 * time.Hour
	writeOnlyLifetime = 365 * 24 * time.Hour
	maxGrants         = 128
	grantFileLimit    = 256 << 10
)

// A grant belongs to the unique account of this data directory. Only this
// projection is visible to the browser, never the token digests or client ID.
type grantView struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Resource        string   `json:"resource"`
	Scope           string   `json:"scope"`
	AllowedSpaces   []string `json:"allowed_spaces,omitempty"`
	AllowedProjects []string `json:"allowed_projects,omitempty"`
	WriteOnly       bool     `json:"write_only,omitempty"`
	Created         int64    `json:"created"`
	LastUsed        int64    `json:"last_used"`
	Expires         int64    `json:"expires"`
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
		validRes := err == nil && (mcpResource(u.Path) || (g.WriteOnly && u.Path == "/api/capture/quick"))
		if !validRes || g.Account != digest(string(owner.Salt)) ||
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
			v := g.grantView
			if len(v.AllowedSpaces) == 0 && !v.WriteOnly {
				v.AllowedSpaces = append([]string(nil), defaultGrantSpaces...)
			}
			out = append(out, v)
		}
	}
	return out
}

func (a *mcpAuthorization) update(id string, name *string, spaces *[]string, projects *[]string) (grantView, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, g := range a.grants {
		if g.ID != id {
			continue
		}
		next := slices.Clone(a.grants)
		if name != nil {
			n := strings.TrimSpace(*name)
			if !validClientName(n) {
				return grantView{}, errors.New("设备名称应为 1 至 64 个字符")
			}
			next[i].Name = n
		}
		if spaces != nil {
			norm, err := normalizeSpaceList(*spaces)
			if err != nil {
				return grantView{}, err
			}
			if !next[i].WriteOnly && len(norm) == 0 {
				return grantView{}, errors.New("至少保留一个可见空间")
			}
			next[i].AllowedSpaces = norm
		}
		if projects != nil {
			seen := map[string]bool{}
			clean := []string{}
			for _, raw := range *projects {
				p := strings.TrimSpace(raw)
				if p == "" || seen[p] {
					continue
				}
				seen[p] = true
				clean = append(clean, p)
			}
			next[i].AllowedProjects = clean
		}
		if err := a.save(next); err != nil {
			return grantView{}, err
		}
		v := next[i].grantView
		if len(v.AllowedSpaces) == 0 && !v.WriteOnly {
			v.AllowedSpaces = append([]string(nil), defaultGrantSpaces...)
		}
		return v, nil
	}
	return grantView{}, os.ErrNotExist
}

func (a *mcpAuthorization) createWriteOnly(origin, account, name string, spaces []string) (grantView, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "移动端快捷写入"
	}
	if !validClientName(name) {
		return grantView{}, "", errors.New("令牌名称应为 1 至 64 个字符")
	}
	norm := []string{}
	if len(spaces) > 0 {
		var err error
		if norm, err = normalizeSpaceList(spaces); err != nil {
			return grantView{}, "", err
		}
	}
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(a.grants), func(g mcpGrant) bool { return now.Unix() >= g.Expires })
	if len(next) >= maxGrants {
		return grantView{}, "", errors.New("授权数量已达上限，请先撤销旧授权")
	}
	token := "sk-verblore-at-" + randomID(32)
	exp := now.Add(writeOnlyLifetime).Unix()
	g := mcpGrant{
		grantView: grantView{
			ID:            randomID(16),
			Name:          name,
			Resource:      origin + "/api/capture/quick",
			Scope:         "capture:write",
			AllowedSpaces: norm,
			WriteOnly:     true,
			Created:       now.Unix(),
			Expires:       exp,
		},
		Account:     account,
		ClientID:    "verblore-capture",
		AccessHash:  digest(token),
		AccessUntil: exp,
	}
	next = append(next, g)
	if err := a.save(next); err != nil {
		return grantView{}, "", err
	}
	return g.grantView, token, nil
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
	return path == "/api/knowledge/worker/claim" ||
		path == "/api/knowledge/worker/complete" ||
		path == "/api/knowledge/worker/fail" ||
		path == "/api/media/worker/claim" ||
		path == "/api/media/worker/complete" ||
		path == "/api/media/worker/fail" ||
		strings.HasPrefix(path, "/api/media/worker/blob/")
}

func isQuickWriteEndpoint(path string) bool {
	return path == "/api/capture/quick" || path == "/api/sync/document"
}

func (a *mcpAuthorization) authorized(r *http.Request) (authScope, bool) {
	path := r.URL.Path
	isMediaBlob := r.Method == http.MethodGet && strings.HasPrefix(path, "/api/media/worker/blob/")
	if !isMediaBlob && r.Method != http.MethodPost {
		return authScope{}, false
	}
	if !isMediaBlob && !mcpResource(path) && path != "/api/hooks/context" && path != "/api/sync/session" && path != "/api/resume" && !isWorkerEndpoint(path) && !isQuickWriteEndpoint(path) {
		return authScope{}, false
	}
	raw := bearerToken(r)
	if !hasAccessTokenPrefix(raw) {
		return authScope{}, false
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
		if g.WriteOnly {
			if !isQuickWriteEndpoint(path) {
				return authScope{}, false
			}
		} else if path == "/api/hooks/context" || path == "/api/sync/session" || path == "/api/resume" || isWorkerEndpoint(path) || isQuickWriteEndpoint(path) {
			if !hasScope(g.Scope, "hooks") || (g.Resource != origin+"/mcp" && g.Resource != origin+"/mcp/antigravity") {
				return authScope{}, false
			}
		} else if g.Resource != origin+path {
			return authScope{}, false
		}
		// Last access is informational. Avoid rewriting the file on every
		// request, and never make the Hook wait for disk persistence.
		if path != "/api/hooks/context" && (g.LastUsed == 0 || now/300 != g.LastUsed/300) {
			next := slices.Clone(a.grants)
			next[i].LastUsed = now
			_ = a.save(next)
		}
		a.grants[i].LastUsed = now
		return grantToAuthScope(g), true
	}
	return authScope{}, false
}
