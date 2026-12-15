package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	rerankLimit          = 15
	rerankModel          = "Qwen/Qwen3-Reranker-0.6B"
	defaultRerankPort    = 17838
	defaultRerankTimeout = 2000
)

// A port, never a URL: no DNS, proxy, Docker gateway, credentials or cloud provider.
type RerankSettings struct {
	Enabled   bool `json:"enabled"`
	Port      int  `json:"port"`
	TimeoutMS int  `json:"timeout_ms"`
}

type rerankStatus struct {
	State      string `json:"state"`
	Candidates int    `json:"candidates,omitempty"`
	Millis     int64  `json:"ms,omitempty"`
}

type reranker struct {
	base    string
	timeout time.Duration
	last    atomic.Pointer[rerankStatus]
}

func (c *RerankSettings) configure() (*reranker, error) {
	if !c.Enabled && c.Port == 0 {
		c.Port = defaultRerankPort
	}
	if c.TimeoutMS == 0 {
		c.TimeoutMS = defaultRerankTimeout
	}
	if c.Port < 1024 || c.Port > 65535 || c.TimeoutMS < 100 || c.TimeoutMS > 5000 {
		return nil, errors.New("本地重排端口需为 1024 到 65535，超时需为 100 到 5000 毫秒")
	}
	if !c.Enabled {
		return nil, nil
	}
	return &reranker{base: "http://127.0.0.1:" + strconv.Itoa(c.Port), timeout: time.Duration(c.TimeoutMS) * time.Millisecond}, nil
}

func (r *reranker) status() rerankStatus {
	if r == nil {
		return rerankStatus{State: "off"}
	}
	if last := r.last.Load(); last != nil {
		return *last
	}
	return rerankStatus{State: "idle"}
}

var rerankHTTP = &http.Client{
	Transport:     &http.Transport{IdleConnTimeout: 15 * time.Second, DisableCompression: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type rerankResponse struct {
	Model  string     `json:"model"`
	Ready  bool       `json:"ready"`
	Scores []*float64 `json:"scores"` // null must not be accepted as zero
}

func (r *reranker) request(ctx context.Context, method, path string, body []byte) (rerankResponse, string) {
	var out rerankResponse
	req, err := http.NewRequestWithContext(ctx, method, r.base+path, bytes.NewReader(body))
	if err != nil {
		return out, "invalid"
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := rerankHTTP.Do(req)
	if err != nil {
		return out, "offline"
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		return out, "busy"
	}
	if resp.StatusCode != http.StatusOK {
		return out, "offline"
	}
	const limit = 4096
	buf, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(buf) > limit || json.Unmarshal(buf, &out) != nil || out.Model != rerankModel {
		return out, "invalid"
	}
	return out, ""
}

// One bounded attempt across both the content-free compatibility probe and scoring.
// Only counters/status are retained. Never include input or server errors in logs.
func (s *Store) rankScores(ctx context.Context, r *reranker, q string, documents []string, probe bool) (scores []float64, state string) {
	if !s.cfg.ranking.CompareAndSwap(false, true) {
		return nil, "busy"
	}
	defer s.cfg.ranking.Store(false)
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	defer func() {
		if ctx.Err() != nil {
			scores, state = nil, "timeout"
		}
		r.last.Store(&rerankStatus{State: state, Candidates: len(documents), Millis: time.Since(start).Milliseconds()})
	}()
	health, problem := r.request(ctx, http.MethodGet, "/health", nil)
	if problem != "" {
		return nil, problem
	}
	if !health.Ready || s.cfg.active.Load().ranker != r {
		return nil, "offline"
	}
	body, _ := json.Marshal(map[string]any{"query": q, "documents": documents})
	response, problem := r.request(ctx, http.MethodPost, "/rerank", body)
	if problem != "" {
		return nil, problem
	}
	if len(response.Scores) != len(documents) || s.cfg.active.Load().ranker != r {
		return nil, "invalid"
	}
	for _, v := range response.Scores {
		// encoding/json rejects NaN, Infinity and out-of-range exponents.
		if v == nil || *v < 0 || *v > 1 {
			return nil, "invalid"
		}
		scores = append(scores, *v)
	}
	if probe {
		if scores[0] <= scores[1] {
			return nil, "invalid"
		}
		return scores, "ready"
	}
	return scores, "applied"
}

func (s *Store) testReranker(ctx context.Context, r *reranker) error {
	if r == nil {
		return errors.New("请先启用并保存本地重排")
	}
	_, state := s.rankScores(ctx, r, "中国的首都是哪里？", []string{"中国的首都是北京。", "苹果是一种水果。"}, true)
	switch state {
	case "ready":
		return nil
	case "busy":
		return errors.New("本地重排正在处理其他请求")
	case "timeout":
		return errors.New("本地重排测试超时")
	case "invalid":
		return errors.New("本地重排模型或评分不符合预期")
	default:
		return errors.New("本地重排未连接，请检查服务和端口")
	}
}

func rerankWindow(f Filter, result Results, question bool) int {
	n := min(len(result.Hits), rerankLimit)
	if result.Mode != "hybrid" || !question || f.Strict || f.Lexical || f.NoRerank || f.View == "archive" || f.Offset >= n || n < 2 {
		return 0
	}
	if utf8.RuneCountInString(f.Q) > 192 || privateText(f.Q) || strings.ContainsAny(f.Q, "\x60\"'“”‘’「」『』") ||
		strings.Contains(f.Q, "原文") || strings.Contains(f.Q, "原话") || strings.Contains(f.Q, "逐字") ||
		strings.Contains(strings.ToLower(f.Q), "verbatim") {
		return 0
	}
	// A confirmed fact or a literal text/title/metadata hit protects the original order.
	for _, h := range result.Hits[:n] {
		if h.Field != "related" {
			return 0
		}
	}
	return n
}

// Read at most twelve messages from the existing filtered snapshot. A long
// conversation contributes only a window around the original passage. Multiple
// chunks of one message must not be mistaken for adjacent messages.
func rerankPassage(ctx context.Context, tx *sql.Tx, h Hit) string {
	if h.Seq < 0 || h.Seq >= h.Count || h.Match == "context" || privateText(h.Preview) {
		return ""
	}
	lo, hi := 0, h.Count
	if h.Count > 12 {
		lo, hi = max(0, h.Seq-4), min(h.Count, h.Seq+5)
	}
	rows, err := tx.QueryContext(ctx, `SELECT seq,passage FROM parts WHERE memory=? AND seq>=? AND seq<?
AND NOT EXISTS (SELECT 1 FROM insights WHERE memory=? AND (NOT valid OR status IN ('superseded','rejected','confirmed')))
ORDER BY id LIMIT 13`, h.ID, lo, hi, h.ID)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var messages []string
	for rows.Next() {
		var seq int
		var text string
		if rows.Scan(&seq, &text) != nil {
			return ""
		}
		if seq != lo+len(messages) {
			return h.Preview
		}
		messages = append(messages, text)
	}
	if rows.Err() != nil || len(messages) == 0 {
		return ""
	}
	if h.Offset != 0 || len(messages) != hi-lo {
		return h.Preview
	}
	pos := h.Seq - lo
	for _, radius := range []int{12, 4, 2, 1, 0} {
		part := strings.Join(messages[max(0, pos-radius):min(len(messages), pos+radius+1)], "\n")
		if utf8.RuneCountInString(part) <= 420 && !privateText(part) {
			return part
		}
	}
	return h.Preview
}

// A protected or disputed source vetoes the whole permutation. Do not forward
// metadata, IDs, summaries or links. Never substitute saved time for source time.
func rerankDocuments(ctx context.Context, tx *sql.Tx, hits []Hit) []string {
	docs := make([]string, len(hits))
	for i, h := range hits {
		text := rerankPassage(ctx, tx, h)
		if text == "" {
			return nil
		}
		at := h.MessageAt
		if at == "" {
			at = h.At
		}
		if t, err := time.Parse(time.RFC3339, at); err == nil {
			at = t.Local().Format(time.DateOnly)
		}
		if _, err := time.Parse(time.DateOnly, at); err == nil {
			text = at + "\n" + text
		}
		docs[i] = text
	}
	return docs
}

// Discount the model's yes/no odds by the original one-based rank. A document
// at rank 5 must have five times the odds of the first hit to displace it.
// Equal scores retain the existing time and ID tie-breaks. Move whole hits only.
func orderByRelevance(hits []Hit, scores []float64) {
	indices := make([]int, len(scores))
	keys := make([]float64, len(scores))
	for i := range indices {
		indices[i] = i
		p := scores[i]
		keys[i] = math.Log(max(p, 1e-6)/max(1-p, 1e-6)) - math.Log(float64(i+1))
	}
	slices.SortStableFunc(indices, func(a, b int) int {
		if keys[a] > keys[b] {
			return -1
		}
		if keys[a] < keys[b] {
			return 1
		}
		return 0
	})
	before := slices.Clone(hits)
	for i, j := range indices {
		hits[i] = before[j]
	}
}
