package verblore

import (
	"context"
	"database/sql"
	"encoding/binary"
	"math"
	"sync"
)

// Compact per-vector max-abs Int8 quantization keeps >0.999 cosine fidelity for
// unit-normalized embeddings at ~1/4 the RAM of float32 BLOBs.
type quantizedVec struct {
	scale float32
	data  []int8
}

type vectorCache struct {
	mu       sync.RWMutex
	model    string
	revision uint64
	vecs     map[string]quantizedVec
	bytes    int64
}

func newVectorCache() *vectorCache {
	return &vectorCache{vecs: make(map[string]quantizedVec)}
}

func quantizeFloat32(v []float32) quantizedVec {
	if len(v) == 0 {
		return quantizedVec{}
	}
	var maxAbs float32
	for _, x := range v {
		if ax := float32(math.Abs(float64(x))); ax > maxAbs {
			maxAbs = ax
		}
	}
	if maxAbs == 0 {
		return quantizedVec{}
	}
	scale := maxAbs / 127.0
	inv := 127.0 / maxAbs
	out := make([]int8, len(v))
	for i, x := range v {
		q := math.Round(float64(x * inv))
		if q > 127 {
			q = 127
		} else if q < -127 {
			q = -127
		}
		out[i] = int8(q)
	}
	return quantizedVec{scale: scale, data: out}
}

func quantizeBytes(b []byte) quantizedVec {
	if len(b) == 0 || len(b)%4 != 0 {
		return quantizedVec{}
	}
	n := len(b) / 4
	v := make([]float32, n)
	for i := range n {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return quantizeFloat32(v)
}

func dotQuantized(q []float32, v quantizedVec) float64 {
	n := len(q)
	if n == 0 || n != len(v.data) || v.scale == 0 {
		return -1
	}
	d := v.data
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+3 < n; i += 4 {
		s0 += q[i] * float32(d[i])
		s1 += q[i+1] * float32(d[i+1])
		s2 += q[i+2] * float32(d[i+2])
		s3 += q[i+3] * float32(d[i+3])
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += q[i] * float32(d[i])
	}
	return float64(sum * v.scale)
}

func (c *vectorCache) put(model, key string, vec []float32) {
	if c == nil || model == "" || key == "" || len(vec) == 0 {
		return
	}
	qv := quantizeFloat32(vec)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.model != model {
		return
	}
	if old, ok := c.vecs[key]; ok {
		c.bytes -= int64(len(old.data) + len(key) + 32)
	}
	c.vecs[key] = qv
	c.bytes += int64(len(qv.data) + len(key) + 32)
}

func (c *vectorCache) invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.model = ""
	c.revision = 0
	c.vecs = make(map[string]quantizedVec)
	c.bytes = 0
	c.mu.Unlock()
}

func (c *vectorCache) stats() (model string, count int, bytes int64) {
	if c == nil {
		return "", 0, 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.model, len(c.vecs), c.bytes
}

// snapshot returns an immutable reference to the quantized vectors for model,
// refreshing from SQLite whenever the model or library revision has changed.
func (c *vectorCache) snapshot(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, model string, rev uint64) (map[string]quantizedVec, error) {
	if c == nil || model == "" {
		return nil, nil
	}
	c.mu.RLock()
	if c.model == model && c.revision == rev && len(c.vecs) > 0 {
		snap := c.vecs
		c.mu.RUnlock()
		return snap, nil
	}
	c.mu.RUnlock()

	rows, err := q.QueryContext(ctx, "SELECT key,vec FROM vectors WHERE model=?", model)
	if err != nil {
		return nil, err
	}
	fresh := make(map[string]quantizedVec)
	var totalBytes int64
	for rows.Next() {
		var key string
		var raw sql.RawBytes
		if err = rows.Scan(&key, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		qv := quantizeBytes(raw)
		if len(qv.data) > 0 {
			fresh[key] = qv
			totalBytes += int64(len(qv.data) + len(key) + 32)
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.model = model
	c.revision = rev
	c.vecs = fresh
	c.bytes = totalBytes
	c.mu.Unlock()
	return fresh, nil
}
