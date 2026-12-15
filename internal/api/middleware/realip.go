package middleware

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
)

type contextKeyRealIP string

const (
	RealIPKey           contextKeyRealIP = "real_ip"
	fromTrustedProxyKey contextKeyRealIP = "from_trusted_proxy"
)

func GetRealIP(ctx context.Context) string {
	if v, ok := ctx.Value(RealIPKey).(string); ok {
		return v
	}
	return ""
}

type trustedProxyState struct {
	mu          sync.RWMutex
	hasExplicit bool
	prefixes    []netip.Prefix
}

var globalTrustedState trustedProxyState

func TrustedRealIP(trustedProxies []string) func(http.Handler) http.Handler {
	ReloadTrustedProxies(trustedProxies)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip, trusted := extractIPAndTrustFromRequest(r)
			ctx := context.WithValue(r.Context(), RealIPKey, ip)
			ctx = context.WithValue(ctx, fromTrustedProxyKey, trusted)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func extractIPFromRequest(r *http.Request) string {
	ip, _ := extractIPAndTrustFromRequest(r)
	return ip
}

func extractIPAndTrustFromRequest(r *http.Request) (string, bool) {
	remoteIP := stripHostPort(r.RemoteAddr)

	globalTrustedState.mu.RLock()
	hasExplicit := globalTrustedState.hasExplicit
	prefixes := globalTrustedState.prefixes
	globalTrustedState.mu.RUnlock()

	if !hasExplicit {
		return remoteIP, false
	}
	remoteAddr, ok := parseNetipAddr(remoteIP)
	if !ok || !isTrustedAddr(remoteAddr, prefixes) {
		return remoteIP, false
	}

	if ip := extractClientIPFromXFF(r.Header.Get("X-Forwarded-For"), prefixes); ip != "" {
		return ip, true
	}
	if addr, ok := parseNetipAddr(strings.TrimSpace(r.Header.Get("X-Real-IP"))); ok {
		return addr.String(), true
	}

	return remoteIP, true
}

func extractClientIPFromXFF(xff string, trustedPrefixes []netip.Prefix) string {
	if xff == "" {
		return ""
	}
	var firstValid netip.Addr
	rest := xff
	for {
		var part string
		if idx := strings.LastIndexByte(rest, ','); idx >= 0 {
			part = rest[idx+1:]
			rest = rest[:idx]
		} else {
			part = rest
			rest = ""
		}
		if addr, ok := parseNetipAddr(strings.TrimSpace(part)); ok {
			firstValid = addr
			// XFF 从左到右表示“客户端 -> 代理链”。从右往左跳过可信代理，遇到的第一个非可信 IP 才是客户端地址。
			if !isTrustedAddr(addr, trustedPrefixes) {
				return addr.String()
			}
		}
		if rest == "" {
			break
		}
	}
	if firstValid.IsValid() {
		// 当整条代理链都在可信列表内时，使用最左侧合法 IP，避免把最后一级代理误记为客户端。
		return firstValid.String()
	}
	return ""
}

func stripHostPort(addr string) string {
	if addr == "" {
		return ""
	}
	if ap, err := netip.ParseAddrPort(addr); err == nil {
		return ap.Addr().Unmap().String()
	}
	if host, _, err := net.SplitHostPort(addr); err == nil && host != "" {
		return host
	}
	return addr
}

func parseNetipAddr(value string) (netip.Addr, bool) {
	if value == "" {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func isTrustedAddr(addr netip.Addr, trustedPrefixes []netip.Prefix) bool {
	if !addr.IsValid() {
		return false
	}
	for _, p := range trustedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func SetTrustedNets(nets []*net.IPNet) {
	prefixes := make([]netip.Prefix, 0, len(nets))
	for _, n := range nets {
		if n == nil {
			continue
		}
		addr, ok := netip.AddrFromSlice(n.IP)
		if !ok {
			continue
		}
		addr = addr.Unmap()
		ones, bits := n.Mask.Size()
		if bits == 128 && addr.Is4() && ones >= 96 {
			ones -= 96
		}
		prefixes = append(prefixes, netip.PrefixFrom(addr, ones).Masked())
	}
	globalTrustedState.mu.Lock()
	defer globalTrustedState.mu.Unlock()
	globalTrustedState.prefixes = prefixes
	globalTrustedState.hasExplicit = len(prefixes) > 0
}

func ReloadTrustedProxies(proxies []string) {
	globalTrustedState.mu.Lock()
	defer globalTrustedState.mu.Unlock()
	reloadTrustedProxiesLocked(proxies)
}

func reloadTrustedProxiesLocked(proxies []string) {
	prefixes := make([]netip.Prefix, 0, len(proxies))
	for _, cidr := range proxies {
		cidr = strings.TrimSpace(cidr)
		if cidr == "" {
			continue
		}
		if p, err := netip.ParsePrefix(cidr); err == nil {
			prefixes = append(prefixes, netip.PrefixFrom(p.Addr().Unmap(), adjustedPrefixBits(p)).Masked())
			continue
		}
		if addr, err := netip.ParseAddr(cidr); err == nil {
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	globalTrustedState.prefixes = prefixes
	globalTrustedState.hasExplicit = len(prefixes) > 0
}

func adjustedPrefixBits(p netip.Prefix) int {
	addr := p.Addr()
	bits := p.Bits()
	if addr.Is4In6() && bits >= 96 {
		return bits - 96
	}
	return bits
}

func IsFromTrustedProxy(r *http.Request) bool {
	if v, ok := r.Context().Value(fromTrustedProxyKey).(bool); ok {
		return v
	}
	globalTrustedState.mu.RLock()
	prefixes := globalTrustedState.prefixes
	globalTrustedState.mu.RUnlock()

	if len(prefixes) == 0 {
		return false
	}
	addr, ok := parseNetipAddr(stripHostPort(r.RemoteAddr))
	if !ok {
		return false
	}
	return isTrustedAddr(addr, prefixes)
}
