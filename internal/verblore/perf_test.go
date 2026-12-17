package verblore

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func seedPerfStore(b *testing.B, sessions int) (*Store, []float32) {
	b.Helper()
	dir := b.TempDir()
	s, err := openStore(filepath.Join(dir, "memories.sqlite"), nil)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.db.Close() })

	dim := 384
	qvec := make([]float32, dim)
	for i := range qvec {
		qvec[i] = float32(math.Sin(float64(i+1) * 0.13))
	}
	var qnorm float64
	for _, x := range qvec {
		qnorm += float64(x * x)
	}
	qnorm = math.Sqrt(qnorm)
	for i := range qvec {
		qvec[i] /= float32(qnorm)
	}

	projects := []string{"Verblore", "Payments", "MobileApp", "Infra", "Design"}
	sources := []string{"Codex", "Antigravity", "ChatGPT", "Gemini", "Claude"}
	tx, err := s.db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < sessions; i++ {
		proj := projects[i%len(projects)]
		src := sources[i%len(sources)]
		m := Memory{
			Meta: Meta{
				ID:      fmt.Sprintf("perf_%04d", i),
				Title:   fmt.Sprintf("%s 跨设备会话同步方案讨论 #%d", proj, i),
				Source:  src,
				Project: proj,
				Kind:    "开发",
				Tags:    []string{"sync", proj},
				At:      fmt.Sprintf("2026-12-%02dT%02d:%02d:00Z", 1+(i%28), i%24, i%60),
				Channel: "hook",
				Writer:  src,
			},
			Messages: []Message{
				{Role: "user", Text: fmt.Sprintf("我们在 %s 项目里需要处理 Windows 兼容性、SQLite WAL 性能优化以及跨端热交接 #%d，请给出实现步骤。", proj, i)},
				{Role: "assistant", Text: fmt.Sprintf("针对 %s 项目的跨平台兼容方案 #%d：1. 补齐 windows/amd64 编译和 PowerShell 安装脚本；2. 为高频列表增加复合索引与内存只读缓存；3. 启用 HTTP gzip 压缩降低远程延迟。", proj, i)},
			},
		}
		var ch Change
		if err := saveMemory(tx, &m, &ch); err != nil {
			tx.Rollback()
			b.Fatal(err)
		}
		// Seed sync_receipts for device status queries.
		device := "mac-office"
		if i%2 == 1 {
			device = "win-home"
		}
		_, err := tx.Exec("INSERT OR REPLACE INTO sync_receipts VALUES(?,?,?,?,?,?)",
			device, fmt.Sprintf("batch_%04d", i), m.ID, float64(i+1), len(m.Messages), m.Saved)
		if err != nil {
			tx.Rollback()
			b.Fatal(err)
		}
	}
	// Seed quantized vectors for parts.
	rows, err := tx.Query("SELECT DISTINCT vector_key FROM parts WHERE vector_key<>''")
	if err != nil {
		tx.Rollback()
		b.Fatal(err)
	}
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			tx.Rollback()
			b.Fatal(err)
		}
		keys = append(keys, k)
	}
	rows.Close()
	buf := make([]byte, dim*4)
	for idx, k := range keys {
		var norm float64
		vec := make([]float32, dim)
		for d := range dim {
			v := float32(math.Sin(float64((idx+1)*(d+1)) * 0.017))
			if idx%50 == 0 {
				v = qvec[d]*0.95 + v*0.05
			}
			vec[d] = v
			norm += float64(v * v)
		}
		norm = math.Sqrt(norm)
		for d := range dim {
			binary.LittleEndian.PutUint32(buf[d*4:], math.Float32bits(vec[d]/float32(norm)))
		}
		if _, err := tx.Exec("INSERT OR REPLACE INTO vectors(key,model,vec) VALUES(?,?,?)", k, "bench-embed", buf); err != nil {
			tx.Rollback()
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	return s, qvec
}

func BenchmarkHotPaths(b *testing.B) {
	s, qvec := seedPerfStore(b, 500)
	ctx := context.Background()

	b.Run("Facets", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := s.facets(); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("FilterOptions", func(b *testing.B) {
		f := Filter{View: "all", Project: "Verblore"}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := s.options(f); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("BrowseList", func(b *testing.B) {
		f := Filter{View: "all", Limit: 60}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := s.search(ctx, f); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("KeywordSearch", func(b *testing.B) {
		f := Filter{Q: "Windows 兼容性 SQLite 性能", View: "all", Limit: 30, Lexical: true}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := s.search(ctx, f); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("ColdKeywordSearch", func(b *testing.B) {
		f := Filter{Q: "Windows 兼容性 SQLite 性能", View: "all", Limit: 30, Lexical: true}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			s.rcache.clear()
			if _, err := s.search(ctx, f); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("ColdBrowseList", func(b *testing.B) {
		f := Filter{View: "all", Limit: 60}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			s.rcache.clear()
			if _, err := s.search(ctx, f); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("ColdSessionList", func(b *testing.B) {
		in := SessionListInput{Limit: 30}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			s.rcache.clear()
			if _, err := s.listSessions(ctx, "http://127.0.0.1:17836", in); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("VectorScore500", func(b *testing.B) {
		tx, err := s.db.Begin()
		if err != nil {
			b.Fatal(err)
		}
		snap, err := s.vcache.snapshot(ctx, tx, "bench-embed", s.cacheRev())
		tx.Rollback()
		if err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			var best float64
			for _, qv := range snap {
				if sim := dotQuantized(qvec, qv); sim > best {
					best = sim
				}
			}
		}
	})

	b.Run("HTTPMemoriesGzip", func(b *testing.B) {
		handler := s.handler("http://127.0.0.1:17836")
		var lastBytes int
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:17836/api/memories?limit=60", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			lastBytes = rec.Body.Len()
		}
		b.ReportMetric(float64(lastBytes), "resp_bytes")
	})
}
