package ingress

import (
	"net"
	"net/netip"
	"sync"
)

type connKey struct {
	addr netip.Addr
	raw  string
}

func makeConnKey(ip string) connKey {
	if addr, err := netip.ParseAddr(ip); err == nil {
		return connKey{addr: addr.Unmap()}
	}
	return connKey{raw: ip}
}

func connKeyFromNetAddr(addr net.Addr) connKey {
	if tcpAddr, ok := addr.(*net.TCPAddr); ok && tcpAddr != nil {
		if ip, ok := netip.AddrFromSlice(tcpAddr.IP); ok {
			return connKey{addr: ip.Unmap()}
		}
	}
	if ap, err := netip.ParseAddrPort(addr.String()); err == nil {
		return connKey{addr: ap.Addr().Unmap()}
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err == nil {
		return makeConnKey(host)
	}
	return makeConnKey(addr.String())
}

type ConnectionLimiter struct {
	mu        sync.Mutex
	globalMax int
	perIPMax  int
	total     int
	byKey     map[connKey]int
}

func NewConnectionLimiter(globalMax, perIPMax int) *ConnectionLimiter {
	if globalMax <= 0 {
		globalMax = 256
	}
	if perIPMax <= 0 {
		perIPMax = 20
	}
	return &ConnectionLimiter{globalMax: globalMax, perIPMax: perIPMax, byKey: make(map[connKey]int)}
}

func (l *ConnectionLimiter) Acquire(ip string) bool {
	return l.acquireKey(makeConnKey(ip))
}

func (l *ConnectionLimiter) acquireKey(key connKey) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= l.globalMax || l.byKey[key] >= l.perIPMax {
		return false
	}
	l.total++
	l.byKey[key]++
	return true
}

func (l *ConnectionLimiter) Release(ip string) {
	l.releaseKey(makeConnKey(ip))
}

func (l *ConnectionLimiter) releaseKey(key connKey) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byKey[key] <= 0 {
		return
	}
	l.total--
	l.byKey[key]--
	if l.byKey[key] == 0 {
		delete(l.byKey, key)
	}
}

func (l *ConnectionLimiter) Counts() (int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total, len(l.byKey)
}

func LimitListener(inner net.Listener, globalMax, perIPMax int) net.Listener {
	return &limitedListener{Listener: inner, limiter: NewConnectionLimiter(globalMax, perIPMax)}
}

type limitedListener struct {
	net.Listener
	limiter *ConnectionLimiter
}

func (l *limitedListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		key := connKeyFromNetAddr(conn.RemoteAddr())
		if l.limiter.acquireKey(key) {
			return &limitedConn{Conn: conn, limiter: l.limiter, key: key}, nil
		}
		_ = conn.Close()
	}
}

type limitedConn struct {
	net.Conn
	limiter *ConnectionLimiter
	key     connKey
	once    sync.Once
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { c.limiter.releaseKey(c.key) })
	return err
}
