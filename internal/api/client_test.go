package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestClassifyAIResponses(t *testing.T) {
	if ok, st, _ := ClassifyGeminiResponse(200, ""); !ok || st != "ok" {
		t.Errorf("expected Gemini 200 ok, got ok=%v st=%q", ok, st)
	}
	if ok, st, _ := ClassifyGeminiResponse(302, "https://www.google.com/sorry/index?continue=..."); ok || st != "captcha" {
		t.Errorf("expected Gemini /sorry captcha, got ok=%v st=%q", ok, st)
	}
	if ok, st, _ := ClassifyGeminiResponse(403, ""); ok || st != "blocked" {
		t.Errorf("expected Gemini 403 blocked, got ok=%v st=%q", ok, st)
	}

	if ok, st, _ := ClassifyClaudeResponse(401); !ok || st != "ok" {
		t.Errorf("expected Claude 401 ok, got ok=%v st=%q", ok, st)
	}
	if ok, st, _ := ClassifyClaudeResponse(405); !ok || st != "ok" {
		t.Errorf("expected Claude 405 ok, got ok=%v st=%q", ok, st)
	}
	if ok, st, _ := ClassifyClaudeResponse(403); ok || st != "blocked" {
		t.Errorf("expected Claude 403 blocked, got ok=%v st=%q", ok, st)
	}

	if ok, st, _ := ClassifyOpenAIResponse(401); !ok || st != "ok" {
		t.Errorf("expected OpenAI 401 ok, got ok=%v st=%q", ok, st)
	}
	if ok, st, _ := ClassifyOpenAIResponse(403); ok || st != "blocked" {
		t.Errorf("expected OpenAI 403 blocked, got ok=%v st=%q", ok, st)
	}
}

func TestTestDelayWithExpectedQueryParams(t *testing.T) {
	var gotPath, gotURL, gotExpected, gotTimeout string
	client := NewClient("http://controller.local", "")
	client.HTTP = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotPath = r.URL.Path
			gotURL = r.URL.Query().Get("url")
			gotExpected = r.URL.Query().Get("expected")
			gotTimeout = r.URL.Query().Get("timeout")
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"delay":123}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	d, err := client.TestDelayWithExpected("SG-01", "https://api.openai.com/v1/models", "200/401", 3500)
	if err != nil {
		t.Fatalf("TestDelayWithExpected failed: %v", err)
	}
	if d != 123 {
		t.Fatalf("expected delay 123, got %d", d)
	}
	if gotPath != "/proxies/SG-01/delay" || gotURL != "https://api.openai.com/v1/models" || gotExpected != "200/401" || gotTimeout != "3500" {
		t.Fatalf("unexpected query params: path=%q url=%q expected=%q timeout=%q", gotPath, gotURL, gotExpected, gotTimeout)
	}
}

func TestNewFreshProxyTransportDisablesKeepAlives(t *testing.T) {
	tr1, err := newFreshProxyTransport(7890)
	if err != nil {
		t.Fatalf("newFreshProxyTransport failed: %v", err)
	}
	tr2, err := newFreshProxyTransport(7890)
	if err != nil {
		t.Fatalf("newFreshProxyTransport failed: %v", err)
	}
	if !tr1.DisableKeepAlives || !tr2.DisableKeepAlives {
		t.Fatalf("expected DisableKeepAlives=true on fresh proxy transports")
	}
	if tr1 == tr2 {
		t.Fatalf("expected distinct http.Transport instances per call to prevent connection pool reuse")
	}
}

func TestMeasureDownloadSpeedBasicAndFallback(t *testing.T) {
	payload := bytes.Repeat([]byte("a"), 256*1024)
	calls := 0
	var gotClose bool
	var gotAcceptEncoding string

	res, err := MeasureDownloadSpeed(context.Background(), DownloadTestOptions{
		MaxBytes: 128 * 1024,
		Timeout:  2 * time.Second,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			gotClose = r.Close
			gotAcceptEncoding = r.Header.Get("Accept-Encoding")
			// Fail first default endpoint with 503 to verify fallback works
			if calls == 1 {
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Body:       io.NopCloser(strings.NewReader("busy")),
					Header:     make(http.Header),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(payload)),
				Header:     make(http.Header),
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("MeasureDownloadSpeed failed: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected fallback to second URL (2 calls), got %d", calls)
	}
	if !gotClose {
		t.Errorf("expected req.Close=true to prevent keep-alive reuse")
	}
	if gotAcceptEncoding != "identity" {
		t.Errorf("expected Accept-Encoding=identity, got %q", gotAcceptEncoding)
	}
	if res.BytesRead != 128*1024 {
		t.Errorf("expected BytesRead=%d, got %d", 128*1024, res.BytesRead)
	}
	if res.BytesPerSec <= 0 || res.MBPerSec <= 0 || res.Mbps <= 0 {
		t.Errorf("expected positive throughput metrics, got %+v", res)
	}
}

type slowReader struct {
	chunkSize int
	delay     time.Duration
	closed    chan struct{}
}

func (s *slowReader) Read(p []byte) (int, error) {
	select {
	case <-s.closed:
		return 0, io.ErrClosedPipe
	case <-time.After(s.delay):
	}
	n := s.chunkSize
	if n > len(p) {
		n = len(p)
	}
	for i := 0; i < n; i++ {
		p[i] = 'x'
	}
	return n, nil
}

func (s *slowReader) Close() error {
	select {
	case <-s.closed:
	default:
		close(s.closed)
	}
	return nil
}

func TestMeasureDownloadSpeedTimeoutWindowIsValid(t *testing.T) {
	sr := &slowReader{chunkSize: 16 * 1024, delay: 30 * time.Millisecond, closed: make(chan struct{})}
	res, err := MeasureDownloadSpeed(context.Background(), DownloadTestOptions{
		URL:      "https://example.test/big.bin",
		MaxBytes: 50 * 1024 * 1024,
		Timeout:  200 * time.Millisecond,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       sr,
				Header:     make(http.Header),
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("expected timeout-window measurement to succeed, got err=%v (res=%+v)", err, res)
	}
	if res.BytesRead < minValidDownloadBytes {
		t.Fatalf("expected at least %d bytes read, got %d", minValidDownloadBytes, res.BytesRead)
	}
	if res.BytesPerSec <= 0 {
		t.Fatalf("expected positive BytesPerSec, got %f", res.BytesPerSec)
	}
}
