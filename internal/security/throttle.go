package security

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// DirUsageBytes computes total bytes used by files under all provided directories.
func DirUsageBytes(dirs ...string) int64 {
	var total int64
	seen := make(map[string]struct{})
	for _, dir := range dirs {
		clean := filepath.Clean(dir)
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		_ = filepath.Walk(clean, func(_ string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				total += info.Size()
			}
			return nil
		})
	}
	return total
}

// ByteLimiter implements a lightweight token-bucket bandwidth limiter in bytes per second.
type ByteLimiter struct {
	mu           sync.Mutex
	bytesPerSec  float64
	burst        float64
	tokens       float64
	lastRefillAt time.Time
}

// NewByteLimiter creates a bandwidth limiter for kbps KB/s (returns nil when kbps <= 0).
func NewByteLimiter(kbps int64) *ByteLimiter {
	if kbps <= 0 {
		return nil
	}
	bps := float64(kbps * 1024)
	burst := bps
	if burst < 32*1024 {
		burst = 32 * 1024
	}
	return &ByteLimiter{
		bytesPerSec:  bps,
		burst:        burst,
		tokens:       burst,
		lastRefillAt: time.Now(),
	}
}

// Wait blocks until n bytes are permitted or ctx is cancelled.
func (b *ByteLimiter) Wait(ctx context.Context, n int) error {
	if b == nil || n <= 0 {
		return nil
	}
	remaining := float64(n)
	for remaining > 0 {
		b.mu.Lock()
		now := time.Now()
		elapsed := now.Sub(b.lastRefillAt).Seconds()
		if elapsed > 0 {
			b.tokens += elapsed * b.bytesPerSec
			if b.tokens > b.burst {
				b.tokens = b.burst
			}
			b.lastRefillAt = now
		}

		chunk := remaining
		if chunk > b.burst {
			chunk = b.burst
		}
		if b.tokens >= chunk {
			b.tokens -= chunk
			remaining -= chunk
			b.mu.Unlock()
			continue
		}
		need := chunk - b.tokens
		waitDur := time.Duration((need / b.bytesPerSec) * float64(time.Second))
		if waitDur < time.Millisecond {
			waitDur = time.Millisecond
		}
		b.mu.Unlock()

		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

// ThrottledReadCloser wraps an io.ReadCloser with bandwidth throttling.
type ThrottledReadCloser struct {
	io.ReadCloser
	ctx     context.Context
	limiter *ByteLimiter
}

// NewThrottledReadCloser returns a rate-limited ReadCloser (or original rc when limiter is nil).
func NewThrottledReadCloser(ctx context.Context, rc io.ReadCloser, limiter *ByteLimiter) io.ReadCloser {
	if limiter == nil || rc == nil {
		return rc
	}
	return &ThrottledReadCloser{ReadCloser: rc, ctx: ctx, limiter: limiter}
}

func (tr *ThrottledReadCloser) Read(p []byte) (int, error) {
	if len(p) > 32*1024 {
		p = p[:32*1024]
	}
	n, err := tr.ReadCloser.Read(p)
	if n > 0 {
		if wErr := tr.limiter.Wait(tr.ctx, n); wErr != nil {
			return n, wErr
		}
	}
	return n, err
}

// ThrottledResponseWriter wraps an http.ResponseWriter with outbound bandwidth throttling.
type ThrottledResponseWriter struct {
	http.ResponseWriter
	ctx     context.Context
	limiter *ByteLimiter
}

// NewThrottledResponseWriter wraps w with outbound bandwidth limiting when limiter is non-nil.
func NewThrottledResponseWriter(ctx context.Context, w http.ResponseWriter, limiter *ByteLimiter) http.ResponseWriter {
	if limiter == nil {
		return w
	}
	return &ThrottledResponseWriter{ResponseWriter: w, ctx: ctx, limiter: limiter}
}

func (tw *ThrottledResponseWriter) Write(p []byte) (int, error) {
	const chunkSize = 32 * 1024
	total := 0
	for len(p) > 0 {
		step := len(p)
		if step > chunkSize {
			step = chunkSize
		}
		if err := tw.limiter.Wait(tw.ctx, step); err != nil {
			return total, err
		}
		n, err := tw.ResponseWriter.Write(p[:step])
		total += n
		if err != nil {
			return total, err
		}
		p = p[step:]
	}
	return total, nil
}

func (tw *ThrottledResponseWriter) Flush() {
	if f, ok := tw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (tw *ThrottledResponseWriter) Unwrap() http.ResponseWriter {
	return tw.ResponseWriter
}
