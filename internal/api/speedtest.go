package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// DefaultDownloadTestBytes caps each node's download probe at 10 MiB to balance accuracy and quota usage.
	DefaultDownloadTestBytes int64 = 10 * 1024 * 1024
	// DefaultDownloadTestTimeout caps the body transfer phase per node.
	DefaultDownloadTestTimeout = 5 * time.Second
	minValidDownloadBytes      = 16 * 1024
)

// DownloadTestOptions configures a single HTTP download throughput probe via manta's local proxy.
type DownloadTestOptions struct {
	MixedPort int
	URL       string
	MaxBytes  int64
	Timeout   time.Duration
	Transport http.RoundTripper // Optional custom RoundTripper (used in unit tests)
}

// DownloadSpeedResult reports the measured throughput for a single download probe.
type DownloadSpeedResult struct {
	URL         string  `json:"url"`
	BytesRead   int64   `json:"bytes_read"`
	DurationMs  int64   `json:"duration_ms"`
	TTFBMs      int64   `json:"ttfb_ms"`
	BytesPerSec float64 `json:"bytes_per_sec"`
	MBPerSec    float64 `json:"mb_per_sec"`
	Mbps        float64 `json:"mbps"`
	StatusCode  int     `json:"status_code,omitempty"`
	Err         string  `json:"error,omitempty"`
}

func defaultSpeedTestURLs(maxBytes int64) []string {
	cfURL := fmt.Sprintf("https://speed.cloudflare.com/__down?bytes=%d", maxBytes)
	cacheflyURL := "https://cachefly.cachefly.net/10mb.test"
	if maxBytes > 10*1024*1024 {
		cacheflyURL = "https://cachefly.cachefly.net/100mb.test"
	}
	return []string{cfURL, cacheflyURL}
}

// MeasureDownloadSpeed measures real sustained download throughput through the local proxy port.
// Each call uses a fresh non-keepalive transport with compression disabled so measurements reflect
// the currently active route without reusing stale TCP sockets.
func MeasureDownloadSpeed(ctx context.Context, opts DownloadTestOptions) (*DownloadSpeedResult, error) {
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultDownloadTestBytes
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultDownloadTestTimeout
	}

	var rt http.RoundTripper
	var closeIdle func()
	if opts.Transport != nil {
		rt = opts.Transport
	} else {
		tr, err := newFreshProxyTransport(opts.MixedPort)
		if err != nil {
			return nil, err
		}
		tr.DisableCompression = true
		headerTimeout := 4 * time.Second
		if timeout < headerTimeout {
			headerTimeout = timeout
		}
		tr.ResponseHeaderTimeout = headerTimeout
		rt = tr
		closeIdle = tr.CloseIdleConnections
	}
	if closeIdle != nil {
		defer closeIdle()
	}

	urls := defaultSpeedTestURLs(maxBytes)
	if u := strings.TrimSpace(opts.URL); u != "" {
		urls = []string{u}
	}

	var lastResult *DownloadSpeedResult
	var lastErr error
	for _, targetURL := range urls {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		res, err := measureSingleURL(ctx, rt, targetURL, maxBytes, timeout)
		if err == nil && res != nil && res.BytesRead > 0 {
			return res, nil
		}
		lastResult = res
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("download speed probe failed")
	}
	if lastResult != nil && lastResult.Err == "" {
		lastResult.Err = lastErr.Error()
	}
	return lastResult, lastErr
}

func measureSingleURL(
	ctx context.Context,
	rt http.RoundTripper,
	targetURL string,
	maxBytes int64,
	timeout time.Duration,
) (*DownloadSpeedResult, error) {
	// Allow separate budget for TLS handshake + headers before the timed body read begins.
	reqCtx, cancel := context.WithTimeout(ctx, timeout+4*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return &DownloadSpeedResult{URL: targetURL, Err: err.Error()}, err
	}
	req.Close = true
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "manta-speedtest/1.0")

	httpClient := &http.Client{Transport: rt}
	reqStart := time.Now()
	resp, err := httpClient.Do(req)
	if err != nil {
		return &DownloadSpeedResult{URL: targetURL, Err: err.Error()}, err
	}
	ttfb := time.Since(reqStart)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		err := fmt.Errorf("HTTP %d", resp.StatusCode)
		return &DownloadSpeedResult{
			URL:        targetURL,
			TTFBMs:     ttfb.Milliseconds(),
			StatusCode: resp.StatusCode,
			Err:        err.Error(),
		}, err
	}

	// Enforce exact body transfer window by closing the body when the timer fires or parent cancels.
	dlDone := make(chan struct{})
	timer := time.AfterFunc(timeout, func() {
		_ = resp.Body.Close()
	})
	go func() {
		select {
		case <-ctx.Done():
			_ = resp.Body.Close()
		case <-dlDone:
		}
	}()

	dlStart := time.Now()
	buf := make([]byte, 32*1024)
	var total int64
	var readErr error
	for total < maxBytes {
		toRead := len(buf)
		if rem := maxBytes - total; rem < int64(toRead) {
			toRead = int(rem)
		}
		n, err := resp.Body.Read(buf[:toRead])
		if n > 0 {
			total += int64(n)
		}
		if err != nil {
			readErr = err
			break
		}
	}
	dlElapsed := time.Since(dlStart)
	timer.Stop()
	close(dlDone)
	_ = resp.Body.Close()

	// If parent context was cancelled externally, surface cancellation cleanly.
	if ctx.Err() != nil {
		return &DownloadSpeedResult{
			URL:        targetURL,
			BytesRead:  total,
			DurationMs: dlElapsed.Milliseconds(),
			TTFBMs:     ttfb.Milliseconds(),
			StatusCode: resp.StatusCode,
			Err:        ctx.Err().Error(),
		}, ctx.Err()
	}

	// Reaching maxBytes, EOF, or hitting the body transfer window with meaningful bytes read are all valid samples.
	hitTimeout := dlElapsed >= timeout-50*time.Millisecond
	valid := total >= maxBytes ||
		(readErr == io.EOF && total > 0) ||
		(hitTimeout && total >= minValidDownloadBytes)

	if !valid {
		if readErr == nil {
			readErr = fmt.Errorf("incomplete download (%d bytes)", total)
		}
		return &DownloadSpeedResult{
			URL:        targetURL,
			BytesRead:  total,
			DurationMs: dlElapsed.Milliseconds(),
			TTFBMs:     ttfb.Milliseconds(),
			StatusCode: resp.StatusCode,
			Err:        readErr.Error(),
		}, readErr
	}

	if dlElapsed < time.Millisecond {
		dlElapsed = time.Millisecond
	}
	bps := float64(total) / dlElapsed.Seconds()
	return &DownloadSpeedResult{
		URL:         targetURL,
		BytesRead:   total,
		DurationMs:  dlElapsed.Milliseconds(),
		TTFBMs:      ttfb.Milliseconds(),
		BytesPerSec: bps,
		MBPerSec:    bps / (1024 * 1024),
		Mbps:        bps * 8 / 1_000_000,
		StatusCode:  resp.StatusCode,
	}, nil
}
