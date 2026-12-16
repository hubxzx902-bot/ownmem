package verblore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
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

// Supports either a loopback Qwen3 sidecar (Mode="local" / legacy Enabled=true)
// or a budgeted OpenAI/Jina/Cohere/SiliconFlow-compatible /rerank API (Mode="external").
type RerankSettings struct {
	Enabled       bool    `json:"enabled"`
	Port          int     `json:"port"`
	TimeoutMS     int     `json:"timeout_ms"`
	Mode          string  `json:"mode,omitempty"`
	ExternalBase  string  `json:"externalBase,omitempty"`
	ExternalModel string  `json:"externalModel,omitempty"`
	Key           string  `json:"key,omitempty"`
	HasKey        bool    `json:"hasKey,omitempty"`
	ClearKey      bool    `json:"clearKey,omitempty"`
	InputRate     float64 `json:"inputRate,omitempty"`
}

type rerankStatus struct {
	State      string `json:"state"`
	Candidates int    `json:"candidates,omitempty"`
	Millis     int64  `json:"ms,omitempty"`
}

type reranker struct {
	base      string
	timeout   time.Duration
	external  *providerCall
	last      atomic.Pointer[rerankStatus]
	ephemeral bool
}

func resolveReranker(c *RerankSettings, prev RerankSettings) error {
	c.ExternalBase = strings.TrimRight(strings.TrimSpace(c.ExternalBase), "/")
	c.ExternalModel = strings.TrimSpace(c.ExternalModel)
	c.Key = strings.TrimSpace(c.Key)
	if c.ClearKey {
		c.Key = ""
	} else if c.Key == "" && prev.ExternalBase == c.ExternalBase {
		c.Key = prev.Key
	}
	c.HasKey = false
	c.ClearKey = false
	if len(c.Key) > 4096 || strings.ContainsAny(c.Key, "\n\r") || len(c.ExternalModel) > 240 || len(c.ExternalBase) > 2048 {
		return errors.New("重排配置字段无效")
	}
	if c.ExternalBase != "" && !validBase(c.ExternalBase) {
		return errors.New("外部重排接口须为 HTTPS 地址，不接受带参数或密钥的 URL。本机兼容服务可用 HTTP")
	}
	if c.InputRate < 0 || c.InputRate > 1000000 {
		return errors.New("请检查重排计费单价")
	}
	if c.Mode == "" {
		if c.Enabled {
			c.Mode = "local"
		} else {
			c.Mode = "off"
		}
	} else if c.Mode == prev.Mode {
		if prev.Enabled && !c.Enabled {
			c.Mode = "off"
		} else if !prev.Enabled && c.Enabled {
			c.Mode = "local"
		}
	}
	if c.Port == 0 && c.Mode != "local" {
		c.Port = defaultRerankPort
	}
	if c.TimeoutMS == 0 {
		if c.Mode == "external" {
			c.TimeoutMS = 4000
		} else {
			c.TimeoutMS = defaultRerankTimeout
		}
	}
	switch c.Mode {
	case "off":
		c.Enabled = false
		if c.Port < 1024 || c.Port > 65535 || c.TimeoutMS < 100 || c.TimeoutMS > 10000 {
			return errors.New("重排端口需为 1024 到 65535，超时需为 100 到 10000 毫秒")
		}
	case "local":
		c.Enabled = true
		if c.Port < 1024 || c.Port > 65535 || c.TimeoutMS < 100 || c.TimeoutMS > 5000 {
			return errors.New("本地重排端口需为 1024 到 65535，超时需为 100 到 5000 毫秒")
		}
	case "external":
		c.Enabled = true
		if c.ExternalBase == "" || c.ExternalModel == "" {
			return errors.New("请填写外部重排服务的 Base URL 和模型名")
		}
		if c.InputRate <= 0 {
			return errors.New("启用外部重排前请填写每百万 Token 的人民币单价，用于控制预算")
		}
		if c.Key == "" && !strings.HasPrefix(c.ExternalBase, "http://") {
			return errors.New("请填写外部重排 API Key。更改服务地址后需要重新输入")
		}
		if c.TimeoutMS < 100 || c.TimeoutMS > 10000 {
			return errors.New("外部重排超时需为 100 到 10000 毫秒")
		}
	default:
		return errors.New("重排模式必须为 off、local 或 external")
	}
	return nil
}

func (c *RerankSettings) configure(s *Store, cfg *activeSettings) (*reranker, error) {
	if c.Mode == "off" || !c.Enabled {
		return nil, nil
	}
	if c.Mode == "external" {
		p := Provider{
			Mode:          "external",
			ExternalBase:  c.ExternalBase,
			ExternalModel: c.ExternalModel,
			Key:           c.Key,
			InputRate:     c.InputRate,
		}
		return &reranker{
			timeout:  time.Duration(c.TimeoutMS) * time.Millisecond,
			external: &providerCall{store: s, config: cfg, provider: p},
		}, nil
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
	if r.external != nil {
		return s.rankScoresExternal(ctx, r, q, documents, probe)
	}
	health, problem := r.request(ctx, http.MethodGet, "/health", nil)
	if problem != "" {
		return nil, problem
	}
	if !health.Ready || (!r.ephemeral && s.cfg.active.Load().ranker != r) {
		return nil, "offline"
	}
	body, _ := json.Marshal(map[string]any{"query": q, "documents": documents})
	response, problem := r.request(ctx, http.MethodPost, "/rerank", body)
	if problem != "" {
		return nil, problem
	}
	if len(response.Scores) != len(documents) || (!r.ephemeral && s.cfg.active.Load().ranker != r) {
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

type externalRerankItem struct {
	Index          int      `json:"index"`
	RelevanceScore *float64 `json:"relevance_score"`
	Score          *float64 `json:"score"`
}

func isDashScopeHost(host string) bool {
	h := strings.ToLower(host)
	return h == "dashscope.aliyuncs.com" || h == "dashscope-intl.aliyuncs.com" || strings.HasSuffix(h, ".maas.aliyuncs.com")
}

// externalRerankRequest adapts both standard Cohere/Jina/SiliconFlow /rerank
// endpoints and Alibaba Cloud DashScope endpoints (native text-rerank and
// /compatible-api/v1/reranks).
func externalRerankRequest(base, model, query string, documents []string) (string, map[string]any) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(base), "/"))
	path := ""
	host := ""
	if err == nil {
		path = strings.ToLower(strings.TrimRight(u.Path, "/"))
		host = u.Hostname()
	}
	if strings.HasSuffix(path, "/text-rerank") || (isDashScopeHost(host) && !strings.Contains(path, "/compatible-api")) {
		route := ""
		switch {
		case strings.HasSuffix(path, "/services/rerank/text-rerank/text-rerank"):
			route = ""
		case strings.HasSuffix(path, "/services/rerank/text-rerank"):
			route = "/text-rerank"
		case strings.HasSuffix(path, "/api/v1"):
			route = "/services/rerank/text-rerank/text-rerank"
		case path == "":
			route = "/api/v1/services/rerank/text-rerank/text-rerank"
		}
		return route, map[string]any{
			"model": model,
			"input": map[string]any{
				"query":     query,
				"documents": documents,
			},
			"parameters": map[string]any{
				"return_documents": false,
			},
		}
	}
	route := "/rerank"
	switch {
	case strings.HasSuffix(path, "/rerank") || strings.HasSuffix(path, "/reranks"):
		route = ""
	case isDashScopeHost(host) && strings.Contains(path, "/compatible-api"):
		route = "/reranks"
	}
	return route, map[string]any{
		"model":            model,
		"query":            query,
		"documents":        documents,
		"return_documents": false,
	}
}

func (s *Store) rankScoresExternal(ctx context.Context, r *reranker, q string, documents []string, probe bool) ([]float64, string) {
	var raw struct {
		Results []externalRerankItem `json:"results"`
		Output  struct {
			Results []externalRerankItem `json:"results"`
		} `json:"output"`
		Data   []externalRerankItem `json:"data"`
		Scores []*float64           `json:"scores"`
	}
	route, payload := externalRerankRequest(r.external.provider.ExternalBase, r.external.provider.ExternalModel, q, documents)
	err := r.external.request(ctx, route, payload, 0, &raw)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "timeout"
		}
		if strings.Contains(err.Error(), "429") || strings.Contains(err.Error(), "503") {
			return nil, "busy"
		}
		if strings.Contains(err.Error(), "预算") {
			return nil, "budget"
		}
		return nil, "offline"
	}
	if !r.ephemeral && s.cfg.active.Load().ranker != r {
		return nil, "invalid"
	}
	scores := make([]float64, len(documents))
	filled := make([]bool, len(documents))
	items := raw.Results
	if len(items) == 0 {
		items = raw.Output.Results
	}
	if len(items) == 0 {
		items = raw.Data
	}
	if len(items) > 0 {
		for _, item := range items {
			val := item.RelevanceScore
			if val == nil {
				val = item.Score
			}
			if item.Index < 0 || item.Index >= len(documents) || filled[item.Index] || val == nil || math.IsNaN(*val) || math.IsInf(*val, 0) || *val < 0 || *val > 1 {
				return nil, "invalid"
			}
			scores[item.Index] = *val
			filled[item.Index] = true
		}
		for _, ok := range filled {
			if !ok {
				return nil, "invalid"
			}
		}
	} else if len(raw.Scores) == len(documents) {
		for i, v := range raw.Scores {
			if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > 1 {
				return nil, "invalid"
			}
			scores[i] = *v
		}
	} else {
		return nil, "invalid"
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
		return errors.New("请先启用并保存重排服务")
	}
	_, state := s.rankScores(ctx, r, "中国的首都是哪里？", []string{"中国的首都是北京。", "苹果是一种水果。"}, true)
	switch state {
	case "ready":
		return nil
	case "busy":
		return errors.New("重排服务正在处理其他请求")
	case "budget":
		return errors.New("外部模型月预算不足，已暂停重排调用")
	case "timeout":
		return errors.New("重排测试超时")
	case "invalid":
		return errors.New("重排模型或评分不符合预期")
	default:
		return errors.New("重排服务未连接，请检查地址、密钥或端口")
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
