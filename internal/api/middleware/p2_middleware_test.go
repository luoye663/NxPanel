package middleware

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRecovererPropagatesErrAbortHandler(t *testing.T) {
	handler := Recoverer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic(http.ErrAbortHandler)
	}))

	defer func() {
		r := recover()
		if r != http.ErrAbortHandler {
			t.Fatalf("recovered = %v, want http.ErrAbortHandler", r)
		}
	}()

	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
}

func TestLoginRateLimiterBoundedStore(t *testing.T) {
	limiter := NewLoginRateLimiter(5, time.Minute)
	defer limiter.Stop()
	limiter.maxEntries = 16

	for i := 0; i < 64; i++ {
		limiter.RecordFail(fmt.Sprintf("198.51.100.%d", i))
	}
	limiter.mu.Lock()
	got := len(limiter.store)
	limiter.mu.Unlock()
	if got > 16 {
		t.Fatalf("store len = %d, want <= 16", got)
	}
}

func TestTrustedRealIPRightToLeftAndProxyContext(t *testing.T) {
	defer ReloadTrustedProxies(nil)

	var gotIP string
	var gotTrusted bool
	h := TrustedRealIP([]string{"10.0.0.0/8", "127.0.0.1"})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotIP = GetRealIP(r.Context())
		gotTrusted = IsFromTrustedProxy(r)
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 198.51.100.9, 10.1.2.3")
	h.ServeHTTP(httptest.NewRecorder(), req)

	if gotIP != "198.51.100.9" || !gotTrusted {
		t.Fatalf("gotIP=%q gotTrusted=%v, want 198.51.100.9 true", gotIP, gotTrusted)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.RemoteAddr = "203.0.113.5:12345"
	req2.Header.Set("X-Forwarded-For", "1.1.1.1")
	h.ServeHTTP(httptest.NewRecorder(), req2)

	if gotIP != "203.0.113.5" || gotTrusted {
		t.Fatalf("gotIP=%q gotTrusted=%v, want 203.0.113.5 false", gotIP, gotTrusted)
	}
}
