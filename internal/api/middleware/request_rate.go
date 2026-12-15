package middleware

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

const requestRateDefaultShards = 16

type requestBucket struct {
	tokens   float64
	updated  time.Time
	lastSeen time.Time
}

type requestBucketShard struct {
	mu         sync.Mutex
	maxEntries int
	buckets    map[string]*requestBucket
}

// RequestTokenBucket is a bounded per-key token bucket sharded to reduce lock contention.
type RequestTokenBucket struct {
	rate   float64
	burst  float64
	shards []requestBucketShard
	now    func() time.Time
}

func NewRequestTokenBucket(rate float64, burst, maxEntries int) *RequestTokenBucket {
	if rate <= 0 {
		rate = 10
	}
	if burst <= 0 {
		burst = 40
	}
	if maxEntries <= 0 {
		maxEntries = 4096
	}
	shardCount := requestRateDefaultShards
	if maxEntries < shardCount {
		shardCount = maxEntries
	}
	shards := make([]requestBucketShard, shardCount)
	base := maxEntries / shardCount
	rem := maxEntries % shardCount
	for i := range shards {
		capEntries := base
		if i < rem {
			capEntries++
		}
		shards[i] = requestBucketShard{
			maxEntries: capEntries,
			buckets:    make(map[string]*requestBucket),
		}
	}
	return &RequestTokenBucket{
		rate:   rate,
		burst:  float64(burst),
		shards: shards,
		now:    time.Now,
	}
}

func (l *RequestTokenBucket) shardFor(key string) *requestBucketShard {
	// FNV-1a 32-bit inline hash avoids allocating hash.Hash32 on every request.
	var h uint32 = 2166136261
	for i := 0; i < len(key); i++ {
		h ^= uint32(key[i])
		h *= 16777619
	}
	return &l.shards[int(h%uint32(len(l.shards)))]
}

func (l *RequestTokenBucket) Allow(key string) bool {
	shard := l.shardFor(key)
	shard.mu.Lock()
	defer shard.mu.Unlock()

	now := l.now()
	b := shard.buckets[key]
	if b == nil {
		if len(shard.buckets) >= shard.maxEntries {
			shard.evictOldestLocked()
		}
		b = &requestBucket{tokens: l.burst, updated: now}
		shard.buckets[key] = b
	}
	elapsed := now.Sub(b.updated).Seconds()
	if elapsed > 0 {
		b.tokens = min(l.burst, b.tokens+elapsed*l.rate)
		b.updated = now
	}
	b.lastSeen = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (s *requestBucketShard) evictOldestLocked() {
	var oldestKey string
	var oldest time.Time
	for key, bucket := range s.buckets {
		if oldestKey == "" || bucket.lastSeen.Before(oldest) {
			oldestKey, oldest = key, bucket.lastSeen
		}
	}
	delete(s.buckets, oldestKey)
}

func (l *RequestTokenBucket) Len() int {
	total := 0
	for i := range l.shards {
		l.shards[i].mu.Lock()
		total += len(l.shards[i].buckets)
		l.shards[i].mu.Unlock()
	}
	return total
}

func RequestRateLimit(limiter *RequestTokenBucket) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := GetRealIP(r.Context())
			if ip == "" {
				ip = r.RemoteAddr
			}
			if limiter.Allow(ip) {
				next.ServeHTTP(w, r)
				return
			}
			rid := GetRequestID(r.Context())
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("X-Request-ID", rid)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request_id": rid, "success": false, "data": nil,
				"error": map[string]any{"code": "TOO_MANY_REQUESTS", "message": "请求过于频繁，请稍后再试"},
			})
		})
	}
}
