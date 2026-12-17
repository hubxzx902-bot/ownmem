package verblore

import (
	"database/sql"
	"strings"
	"sync"
	"time"
)

const (
	maxReadCacheEntries  = 128
	maxQueryEmbedEntries = 256
	queryEmbedTTL        = 10 * time.Minute
)

// readCache stores revision-stamped read-only query results in memory so hot
// browse/facets/filter/session-list paths avoid repeated SQLite scans while
// remaining strictly consistent with every mutation.
type readCache struct {
	mu      sync.RWMutex
	rev     uint64
	entries map[string]any
}

func newReadCache() *readCache {
	return &readCache{entries: make(map[string]any, 32)}
}

func (c *readCache) get(rev uint64, key string) (any, bool) {
	if c == nil || key == "" {
		return nil, false
	}
	c.mu.RLock()
	if c.rev != rev {
		c.mu.RUnlock()
		return nil, false
	}
	v, ok := c.entries[key]
	c.mu.RUnlock()
	return v, ok
}

func (c *readCache) set(rev uint64, key string, val any) {
	if c == nil || key == "" {
		return
	}
	c.mu.Lock()
	if c.rev != rev {
		c.rev = rev
		c.entries = make(map[string]any, 32)
	} else if len(c.entries) >= maxReadCacheEntries {
		// Evict entire map cheaply to keep bounded memory without LRU lock overhead.
		c.entries = make(map[string]any, 32)
	}
	c.entries[key] = val
	c.mu.Unlock()
}

func (c *readCache) clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.rev = 0
	c.entries = make(map[string]any, 32)
	c.mu.Unlock()
}

type queryEmbedEntry struct {
	vec []float32
	exp time.Time
}

// embedQueryCache caches recent query embeddings in memory to eliminate
// repeated external HTTP round-trips on identical queries.
type embedQueryCache struct {
	mu      sync.RWMutex
	entries map[string]queryEmbedEntry
}

func newEmbedQueryCache() *embedQueryCache {
	return &embedQueryCache{entries: make(map[string]queryEmbedEntry, 64)}
}

func (c *embedQueryCache) get(model, query string) ([]float32, bool) {
	if c == nil || model == "" || query == "" {
		return nil, false
	}
	key := model + "\x00" + query
	c.mu.RLock()
	entry, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok || time.Now().After(entry.exp) {
		return nil, false
	}
	return entry.vec, true
}

func (c *embedQueryCache) put(model, query string, vec []float32) {
	if c == nil || model == "" || query == "" || len(vec) == 0 {
		return
	}
	key := model + "\x00" + query
	copied := make([]float32, len(vec))
	copy(copied, vec)
	c.mu.Lock()
	if len(c.entries) >= maxQueryEmbedEntries {
		now := time.Now()
		for k, v := range c.entries {
			if now.After(v.exp) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= maxQueryEmbedEntries {
			c.entries = make(map[string]queryEmbedEntry, 64)
		}
	}
	c.entries[key] = queryEmbedEntry{vec: copied, exp: time.Now().Add(queryEmbedTTL)}
	c.mu.Unlock()
}

func (s *Store) readCacheGet(key string) (any, bool) {
	if s == nil || s.rcache == nil {
		return nil, false
	}
	return s.rcache.get(s.libraryRevision.Load(), key)
}

func (s *Store) readCacheSet(key string, val any) {
	if s == nil || s.rcache == nil {
		return
	}
	s.rcache.set(s.libraryRevision.Load(), key, val)
}

func memoryPreviewText(messages []Message) string {
	for _, msg := range messages {
		txt := strings.TrimSpace(msg.Text)
		if txt != "" {
			return excerpt(strings.Join(strings.Fields(txt), " "), 240)
		}
	}
	return ""
}

// initV13 adds the denormalized memories.preview column (eliminating correlated
// parts subqueries on browse/session listings) plus high-impact browse and
// cross-device sync indexes.
func initV13(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cols int
	_ = tx.QueryRow(`SELECT count(*) FROM pragma_table_info('memories') WHERE name='preview'`).Scan(&cols)
	if cols == 0 {
		if _, err = tx.Exec(`ALTER TABLE memories ADD COLUMN preview TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	stmts := []string{
		`UPDATE memories SET preview=coalesce((SELECT substr(passage, 1, 240) FROM parts p WHERE p.memory=memories.id ORDER BY p.id LIMIT 1), '') WHERE preview=''`,
		`CREATE INDEX IF NOT EXISTS memories_browse_saved ON memories(archived, saved DESC, id)`,
		`CREATE INDEX IF NOT EXISTS memories_browse_at ON memories(archived, at DESC, saved DESC, id)`,
		`CREATE INDEX IF NOT EXISTS memories_browse_fav ON memories(archived, favorite DESC, saved DESC)`,
		`CREATE INDEX IF NOT EXISTS sync_receipts_device ON sync_receipts(device, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS sync_receipts_memory ON sync_receipts(memory_id, created_at DESC)`,
		`PRAGMA user_version = 13`,
	}
	for _, stmt := range stmts {
		if _, err = tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}
