package ratelimit

import (
	"sync"
	"time"
)

// BlockedIP summarizes a temporarily locked-out IP address.
type BlockedIP struct {
	IP          string    `json:"ip"`
	Failures    int       `json:"failures"`
	BlockedUtil time.Time `json:"blocked_until"`
	RetryAfterS int       `json:"retry_after_sec"`
}

type ipRecord struct {
	failures     []time.Time
	blockedUntil time.Time
}

// Limiter tracks authentication failures per IP and enforces temporary lockouts.
type Limiter struct {
	mu          sync.Mutex
	enabled     bool
	maxAttempts int
	window      time.Duration
	records     map[string]*ipRecord
}

// New creates a new brute-force auth rate limiter.
func New(enabled bool, maxAttempts int, window time.Duration) *Limiter {
	if maxAttempts < 1 {
		maxAttempts = 10
	}
	if window < time.Second {
		window = 5 * time.Minute
	}
	return &Limiter{
		enabled:     enabled,
		maxAttempts: maxAttempts,
		window:      window,
		records:     make(map[string]*ipRecord),
	}
}

// Configure updates limiter settings dynamically.
func (l *Limiter) Configure(enabled bool, maxAttempts int, window time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.enabled = enabled
	if maxAttempts >= 1 {
		l.maxAttempts = maxAttempts
	}
	if window >= time.Second {
		l.window = window
	}
}

// Check returns whether ip is currently blocked and the remaining retry-after seconds.
func (l *Limiter) Check(ip string) (blocked bool, retryAfterSec int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.enabled {
		return false, 0
	}
	rec, ok := l.records[ip]
	if !ok {
		return false, 0
	}
	now := time.Now()
	if now.Before(rec.blockedUntil) {
		sec := int(rec.blockedUntil.Sub(now).Seconds()) + 1
		return true, sec
	}
	return false, 0
}

// RecordFailure logs a failed auth attempt and locks out the IP if threshold is reached.
func (l *Limiter) RecordFailure(ip string) (blocked bool, retryAfterSec int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.enabled {
		return false, 0
	}
	now := time.Now()
	rec, ok := l.records[ip]
	if !ok {
		rec = &ipRecord{}
		l.records[ip] = rec
	}

	cutoff := now.Add(-l.window)
	kept := rec.failures[:0]
	for _, ts := range rec.failures {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now)
	rec.failures = kept

	if len(rec.failures) >= l.maxAttempts {
		rec.blockedUntil = now.Add(l.window)
		return true, int(l.window.Seconds())
	}
	l.pruneLocked(now)
	return false, 0
}

// RecordSuccess clears failure history for ip after a successful authentication.
func (l *Limiter) RecordSuccess(ip string) {
	l.mu.Lock()
	delete(l.records, ip)
	l.mu.Unlock()
}

// Blocked returns all currently blocked IP addresses.
func (l *Limiter) Blocked() []BlockedIP {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	l.pruneLocked(now)
	out := make([]BlockedIP, 0)
	for ip, rec := range l.records {
		if now.Before(rec.blockedUntil) {
			out = append(out, BlockedIP{
				IP:          ip,
				Failures:    len(rec.failures),
				BlockedUtil: rec.blockedUntil.UTC(),
				RetryAfterS: int(rec.blockedUntil.Sub(now).Seconds()) + 1,
			})
		}
	}
	return out
}

// Unblock removes a single IP (or all IPs if ip == "") from the limiter.
func (l *Limiter) Unblock(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ip == "" {
		l.records = make(map[string]*ipRecord)
		return
	}
	delete(l.records, ip)
}

func (l *Limiter) pruneLocked(now time.Time) {
	if len(l.records) < 64 {
		return
	}
	cutoff := now.Add(-l.window)
	for ip, rec := range l.records {
		if now.After(rec.blockedUntil) {
			hasRecent := false
			for _, ts := range rec.failures {
				if ts.After(cutoff) {
					hasRecent = true
					break
				}
			}
			if !hasRecent {
				delete(l.records, ip)
			}
		}
	}
}
