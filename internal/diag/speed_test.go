package diag

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/0xfelixli/manta/internal/api"
)

type stubRT func(*http.Request) (*http.Response, error)

func (f stubRT) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonResp(status int, v any) *http.Response {
	b, _ := json.Marshal(v)
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(string(b))),
		Header:     make(http.Header),
	}
}

func TestBenchmarkDownloadSpeedSelectsFastestAndRestoresMode(t *testing.T) {
	var (
		mu             sync.Mutex
		currentMode    = "rule"
		globalNow      = "PROXY"
		proxyNow       = "HK-01"
		closedConns    = 0
		modeHistory    []string
		testedDownload []string
	)

	delays := map[string]int{
		"HK-01": 45,  // lowest latency, slow download
		"JP-01": 90,  // medium latency, fastest download
		"US-01": 180, // higher latency, fast download
		"SG-01": 240, // pruned by TopN=3
		"DEAD":  0,   // dead
	}
	speedsMBps := map[string]float64{
		"HK-01": 2.5,
		"JP-01": 24.0,
		"US-01": 15.0,
		"SG-01": 50.0,
	}

	client := api.NewClient("http://controller.local", "")
	client.HTTP = &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()

			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/configs":
				return jsonResp(200, map[string]any{"mode": currentMode, "mixed-port": 7890}), nil

			case r.Method == http.MethodPatch && r.URL.Path == "/configs":
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if m, ok := body["mode"].(string); ok {
					currentMode = m
					modeHistory = append(modeHistory, m)
				}
				return jsonResp(204, nil), nil

			case r.Method == http.MethodGet && r.URL.Path == "/proxies":
				return jsonResp(200, map[string]any{
					"proxies": map[string]any{
						"GLOBAL": map[string]any{
							"name": "GLOBAL",
							"type": "Selector",
							"now":  globalNow,
							"all":  []string{"PROXY", "HK-01", "JP-01", "US-01", "SG-01", "DEAD"},
						},
						"PROXY": map[string]any{
							"name": "PROXY",
							"type": "Selector",
							"now":  proxyNow,
							"all":  []string{"HK-01", "JP-01", "US-01", "SG-01", "DEAD"},
						},
					},
				}), nil

			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/proxies/") && strings.HasSuffix(r.URL.Path, "/delay"):
				rawName := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay")
				name, _ := url.PathUnescape(rawName)
				d := delays[name]
				if d <= 0 {
					return jsonResp(504, map[string]any{"message": "timeout"}), nil
				}
				return jsonResp(200, map[string]any{"delay": d}), nil

			case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/proxies/"):
				rawGroup := strings.TrimPrefix(r.URL.Path, "/proxies/")
				group, _ := url.PathUnescape(rawGroup)
				var body struct {
					Name string `json:"name"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				switch group {
				case "GLOBAL":
					globalNow = body.Name
				case "PROXY":
					proxyNow = body.Name
				}
				return jsonResp(204, nil), nil

			case r.Method == http.MethodDelete && r.URL.Path == "/connections":
				closedConns++
				return jsonResp(204, nil), nil
			}
			return jsonResp(404, nil), nil
		}),
	}

	report, err := BenchmarkDownloadSpeed(context.Background(), SpeedBenchmarkOptions{
		Client:     client,
		MixedPort:  7890,
		GroupName:  "PROXY",
		Candidates: []string{"HK-01", "JP-01", "US-01", "SG-01", "DEAD"},
		TopN:       3,
		SwitchBest: true,
		MeasureFn: func(_ context.Context, _ api.DownloadTestOptions) (*api.DownloadSpeedResult, error) {
			mu.Lock()
			active := globalNow
			mode := currentMode
			testedDownload = append(testedDownload, active)
			mu.Unlock()

			if mode != "global" {
				t.Errorf("expected daemon to be in global mode during speed probe, got %q", mode)
			}
			mbps := speedsMBps[active]
			bps := mbps * 1024 * 1024
			return &api.DownloadSpeedResult{
				URL:         "https://speed.cloudflare.com/__down?bytes=10485760",
				BytesRead:   10 * 1024 * 1024,
				DurationMs:  500,
				BytesPerSec: bps,
				MBPerSec:    mbps,
				Mbps:        bps * 8 / 1_000_000,
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("BenchmarkDownloadSpeed failed: %v", err)
	}

	if report.TestedLatency != 5 || report.AliveLatency != 4 || report.TestedDownload != 3 {
		t.Fatalf("unexpected counts: %+v", report)
	}
	if report.Best == nil || report.Best.Node != "JP-01" {
		t.Fatalf("expected JP-01 to win download speed benchmark, got %+v", report.Best)
	}
	if !report.Switched {
		t.Fatalf("expected Switched=true")
	}
	if proxyNow != "JP-01" {
		t.Fatalf("expected PROXY group switched to JP-01, got %q", proxyNow)
	}
	if currentMode != "rule" {
		t.Fatalf("expected original mode 'rule' to be restored, got %q (history=%v)", currentMode, modeHistory)
	}
	if globalNow != "PROXY" {
		t.Fatalf("expected original GLOBAL selection 'PROXY' to be restored, got %q", globalNow)
	}
	if closedConns != 1 {
		t.Fatalf("expected CloseAllConnections called once after switching, got %d", closedConns)
	}
	if len(testedDownload) != 3 || testedDownload[0] != "HK-01" || testedDownload[1] != "JP-01" || testedDownload[2] != "US-01" {
		t.Fatalf("expected top-3 latency nodes tested in order [HK-01 JP-01 US-01], got %v", testedDownload)
	}
}
