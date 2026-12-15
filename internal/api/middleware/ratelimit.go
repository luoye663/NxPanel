package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

type failRecord struct {
	count       int
	windowStart time.Time
}

const defaultLoginRateLimitMaxEntries = 8192

type LoginRateLimiter struct {
	maxFailures int
	window      time.Duration
	maxEntries  int
	mu          sync.Mutex
	store       map[string]*failRecord
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	stopOnce    sync.Once
}

func NewLoginRateLimiter(maxFailures int, window time.Duration) *LoginRateLimiter {
	return NewLoginRateLimiterWithContext(context.Background(), maxFailures, window)
}

func NewLoginRateLimiterWithContext(parent context.Context, maxFailures int, window time.Duration) *LoginRateLimiter {
	ctx, cancel := context.WithCancel(parent)
	limiter := &LoginRateLimiter{
		maxFailures: maxFailures,
		window:      window,
		maxEntries:  defaultLoginRateLimitMaxEntries,
		store:       make(map[string]*failRecord),
		cancel:      cancel,
	}
	limiter.wg.Add(1)
	go func() {
		defer limiter.wg.Done()
		limiter.cleanup(ctx)
	}()
	return limiter
}

func (l *LoginRateLimiter) Stop() {
	l.stopOnce.Do(l.cancel)
	l.wg.Wait()
}

func (l *LoginRateLimiter) ReloadConfig(maxFailures int, window time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.maxFailures = maxFailures
	l.window = window
}

func (l *LoginRateLimiter) Check(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.checkLocked(ip)
}

func (l *LoginRateLimiter) checkLocked(ip string) bool {
	rec, ok := l.store[ip]
	if !ok {
		return true
	}
	if time.Since(rec.windowStart) >= l.window {
		return true
	}
	return rec.count < l.maxFailures
}

func (l *LoginRateLimiter) RecordFail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	rec, ok := l.store[ip]
	if !ok {
		maxEntries := l.maxEntries
		if maxEntries <= 0 {
			maxEntries = defaultLoginRateLimitMaxEntries
		}
		if len(l.store) >= maxEntries {
			l.evictLocked(now)
		}
		l.store[ip] = &failRecord{count: 1, windowStart: now}
		return
	}
	if now.Sub(rec.windowStart) >= l.window {
		rec.count = 1
		rec.windowStart = now
		return
	}
	rec.count++
}

func (l *LoginRateLimiter) evictLocked(now time.Time) {
	var oldestKey string
	var oldest time.Time
	evictedExpired := false
	for k, rec := range l.store {
		if now.Sub(rec.windowStart) >= l.window {
			delete(l.store, k)
			evictedExpired = true
			continue
		}
		if oldestKey == "" || rec.windowStart.Before(oldest) {
			oldestKey, oldest = k, rec.windowStart
		}
	}
	if !evictedExpired && oldestKey != "" {
		delete(l.store, oldestKey)
	}
}

func (l *LoginRateLimiter) CheckAndRecord(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.checkLocked(ip) {
		return false
	}
	return true
}

func (l *LoginRateLimiter) FailCount(ip string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.store[ip]
	if !ok {
		return 0
	}
	if time.Since(rec.windowStart) >= l.window {
		return 0
	}
	return rec.count
}

func (l *LoginRateLimiter) Reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.store, ip)
}

func (l *LoginRateLimiter) cleanup(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			l.mu.Lock()
			now := time.Now()
			for ip, rec := range l.store {
				if now.Sub(rec.windowStart) >= l.window {
					delete(l.store, ip)
				}
			}
			l.mu.Unlock()
		}
	}
}

func LoginRateLimitMiddleware(limiter *LoginRateLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := GetRealIP(r.Context())
			if ip == "" {
				ip = r.RemoteAddr
			}
			if !limiter.Check(ip) {
				writeRateLimitError(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func writeRateLimitError(w http.ResponseWriter, r *http.Request) {
	rid := GetRequestID(r.Context())
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Request-ID", rid)
	w.WriteHeader(http.StatusTooManyRequests)

	resp := map[string]any{
		"request_id": rid,
		"success":    false,
		"data":       nil,
		"error": map[string]any{
			"code":    "TOO_MANY_REQUESTS",
			"message": "登录失败次数过多，请稍后再试",
		},
	}
	_ = json.NewEncoder(w).Encode(resp)
}
