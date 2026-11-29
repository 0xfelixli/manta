package api

import (
	"io"
	"net/http"
	"strings"
	"testing"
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
