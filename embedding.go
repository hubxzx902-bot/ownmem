package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// Only loopback or Docker's host gateway is allowed. No cloud fallback, proxy or redirects.
type Engine struct {
	endpoint string
	model    string
	remote   *providerCall
	online   atomic.Bool
	client   *http.Client
}

func newEngine(base, model string) (*Engine, error) {
	if base == "" {
		return nil, nil
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || model == "" || strings.Contains(model, "cloud") {
		return nil, errors.New("需要本地 Ollama 地址和模型名")
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1", "host.docker.internal":
	default:
		return nil, errors.New("只允许本机 Ollama 服务")
	}
	return &Engine{endpoint: "http://" + u.Host + "/api/embed", model: model, client: &http.Client{
		Timeout: 45 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 2, IdleConnTimeout: time.Minute},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (e *Engine) encode(ctx context.Context, texts []string) ([][]float32, error) {
	if e.remote != nil {
		return e.remote.embed(ctx, texts)
	}
	body, _ := json.Marshal(map[string]any{"model": e.model, "input": texts, "keep_alive": "3m", "options": map[string]any{"num_ctx": 2048}})
	req, err := http.NewRequestWithContext(ctx, "POST", e.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("请检查本地向量模型")
	}
	var data struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&data) != nil || len(data.Embeddings) != len(texts) {
		return nil, errors.New("向量返回异常")
	}
	return normalize(data.Embeddings)
}
func normalize(vecs [][]float32) ([][]float32, error) {
	for _, vec := range vecs {
		var norm float64
		for _, x := range vec {
			norm += float64(x) * float64(x)
		}
		if norm <= 0 || math.IsInf(norm, 0) || math.IsNaN(norm) {
			return nil, errors.New("空向量")
		}
		z := float32(math.Sqrt(norm))
		for i := range vec {
			vec[i] /= z
		}
	}
	return vecs, nil
}

func floats(v []float32) []byte {
	b := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}
func cosine(q []float32, b []byte) float64 {
	if len(q) == 0 || len(b) != 4*len(q) {
		return -1
	}
	var score float64
	for i, x := range q {
		score += float64(x) * float64(math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:])))
	}
	return score
}

func (s *Store) embedBatch(ctx context.Context) (int, error) {
	e := s.embedder()
	if e == nil {
		return 0, nil
	}
	var keys []string
	present := map[string]bool{}
	var texts []string
	rows, err := s.db.QueryContext(ctx, `SELECT p.vector_key,CASE WHEN p.seq=0 THEN m.title ELSE '' END,p.passage FROM parts p JOIN memories m ON m.id=p.memory
 WHERE m.archived=0 AND NOT EXISTS(SELECT 1 FROM vectors v WHERE v.key=p.vector_key AND v.model=?) ORDER BY p.id DESC LIMIT 64`, e.model)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var key string
		var title, p string
		if err = rows.Scan(&key, &title, &p); err != nil {
			rows.Close()
			return 0, err
		}
		if present[key] {
			continue
		}
		present[key] = true
		keys = append(keys, key)
		if digest(p) != key {
			p = title + "\n" + p
		}
		texts = append(texts, p)
		if len(texts) >= 8 {
			break
		}
	}
	rows.Close()
	if len(keys) == 0 || rows.Err() != nil {
		return 0, rows.Err()
	}
	// Model work must happen outside transactions. Only persist results that still have at least one reference.
	vecs, err := e.encode(ctx, texts)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for i, key := range keys {
		if _, err = tx.Exec("INSERT OR IGNORE INTO vectors(key,model,vec) SELECT ?,?,? WHERE EXISTS(SELECT 1 FROM parts WHERE vector_key=?)", key, e.model, floats(vecs[i]), key); err != nil {
			return 0, err
		}
	}
	return len(keys), tx.Commit()
}
func (s *Store) indexLoop(ctx context.Context) {
	timer := time.NewTicker(45 * time.Second)
	defer timer.Stop()
	s.signal()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-s.cfg.wake:
		}
		for ctx.Err() == nil {
			e := s.embedder()
			if e == nil {
				break
			}
			n, err := s.embedBatch(ctx)
			if err != nil {
				e.online.Store(false)
				break
			}
			if n == 0 {
				break
			}
			e.online.Store(true)
		}
	}
}
