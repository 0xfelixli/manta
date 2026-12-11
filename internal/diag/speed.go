package diag

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/0xfelixli/manta/internal/api"
)

// DefaultSpeedTopN is the default number of lowest-latency alive nodes to download-test.
const DefaultSpeedTopN = 6

// NodeSpeedResult captures latency and measured download throughput for a single node.
type NodeSpeedResult struct {
	Node        string  `json:"node"`
	DelayMs     int     `json:"delay_ms"`
	BytesRead   int64   `json:"bytes_read"`
	DurationMs  int64   `json:"duration_ms"`
	TTFBMs      int64   `json:"ttfb_ms"`
	BytesPerSec float64 `json:"bytes_per_sec"`
	MBPerSec    float64 `json:"mb_per_sec"`
	Mbps        float64 `json:"mbps"`
	OK          bool    `json:"ok"`
	Err         string  `json:"error,omitempty"`
}

// SpeedBenchmarkOptions configures a two-stage latency + real download speed benchmark.
type SpeedBenchmarkOptions struct {
	Client     *api.Client
	MixedPort  int
	GroupName  string
	Candidates []string
	TopN       int           // Max lowest-latency alive nodes to download-test (<= 0 tests all alive)
	MaxBytes   int64         // Per-node byte cap (defaults to api.DefaultDownloadTestBytes)
	Timeout    time.Duration // Per-node body transfer window (defaults to api.DefaultDownloadTestTimeout)
	URL        string        // Optional custom speedtest URL
	SwitchBest bool          // Switch GroupName to the highest-throughput node and close stale connections

	OnProgress func(idx, total int, res NodeSpeedResult)
	MeasureFn  func(ctx context.Context, opts api.DownloadTestOptions) (*api.DownloadSpeedResult, error)
}

// SpeedBenchmarkReport summarizes the full download speed benchmark run.
type SpeedBenchmarkReport struct {
	Group          string            `json:"group"`
	TestedLatency  int               `json:"tested_latency"`
	AliveLatency   int               `json:"alive_latency"`
	TestedDownload int               `json:"tested_download"`
	Succeeded      int               `json:"succeeded"`
	Best           *NodeSpeedResult  `json:"best,omitempty"`
	Switched       bool              `json:"switched"`
	Results        []NodeSpeedResult `json:"results"`
}

// BenchmarkDownloadSpeed screens candidate nodes by latency, then sequentially measures real
// sustained download speed through each top candidate while preserving and restoring the daemon's
// routing mode and GLOBAL selection.
func BenchmarkDownloadSpeed(ctx context.Context, opts SpeedBenchmarkOptions) (*SpeedBenchmarkReport, error) {
	if opts.Client == nil {
		return nil, fmt.Errorf("missing API client")
	}
	if len(opts.Candidates) == 0 {
		return nil, fmt.Errorf("no candidate nodes to benchmark")
	}

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = api.DefaultDownloadTestBytes
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = api.DefaultDownloadTestTimeout
	}
	measureFn := opts.MeasureFn
	if measureFn == nil {
		measureFn = api.MeasureDownloadSpeed
	}

	// Stage 1: concurrent HTTP-204 latency screening to prune dead nodes and rank candidates.
	type latencyCandidate struct {
		node    string
		delayMs int
	}
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		alive []latencyCandidate
		sem   = make(chan struct{}, 8)
	)
	for _, n := range opts.Candidates {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			d, err := opts.Client.TestDelay(name, "http://www.gstatic.com/generate_204", 3500)
			if err == nil && d > 0 {
				mu.Lock()
				alive = append(alive, latencyCandidate{node: name, delayMs: d})
				mu.Unlock()
			}
		}(n)
	}
	wg.Wait()

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(alive) == 0 {
		return nil, fmt.Errorf("all %d candidate nodes timed out during latency screening", len(opts.Candidates))
	}

	sort.SliceStable(alive, func(i, j int) bool {
		return alive[i].delayMs < alive[j].delayMs
	})

	selected := alive
	if opts.TopN > 0 && len(selected) > opts.TopN {
		selected = selected[:opts.TopN]
	}

	// Snapshot daemon routing state so we can temporarily force traffic through each candidate
	// via GLOBAL mode (bypassing Rule-mode overrides/DIRECT rules) and reliably restore afterwards.
	origMode := ""
	if liveCfg, err := opts.Client.GetConfigs(); err == nil && liveCfg != nil {
		origMode = strings.ToLower(strings.TrimSpace(liveCfg.Mode))
	}
	proxies, _ := opts.Client.GetProxies()
	globalGroup, hasGlobal := proxies["GLOBAL"]
	origGlobalNow := globalGroup.Now
	origGroupNow := ""
	if g, ok := proxies[opts.GroupName]; ok {
		origGroupNow = g.Now
	}

	modeSwitched := false
	globalSwitched := false
	groupTouched := false
	var restoreOnce sync.Once
	restoreRouting := func() {
		restoreOnce.Do(func() {
			if globalSwitched && origGlobalNow != "" {
				_ = opts.Client.SelectProxy("GLOBAL", origGlobalNow)
			}
			if modeSwitched && origMode != "" && origMode != "global" {
				_ = opts.Client.SetMode(origMode)
			}
			if groupTouched && !opts.SwitchBest && origGroupNow != "" && opts.GroupName != "" {
				_ = opts.Client.SelectProxy(opts.GroupName, origGroupNow)
			}
		})
	}
	defer restoreRouting()

	// Check whether GLOBAL can route at least one candidate so we know whether to enter global mode.
	useGlobal := false
	if hasGlobal && len(globalGroup.All) > 0 {
		for _, c := range selected {
			if containsString(globalGroup.All, c.node) {
				useGlobal = true
				break
			}
		}
	}
	if useGlobal && origMode != "global" {
		if err := opts.Client.SetMode("global"); err == nil {
			modeSwitched = true
		} else {
			useGlobal = false
		}
	}

	// Stage 2: sequential real download throughput measurement.
	results := make([]NodeSpeedResult, 0, len(selected))
	succeeded := 0
	for i, cand := range selected {
		if ctx.Err() != nil {
			break
		}

		var routeErr error
		if useGlobal && containsString(globalGroup.All, cand.node) {
			routeErr = opts.Client.SelectProxy("GLOBAL", cand.node)
			if routeErr == nil {
				globalSwitched = true
			}
		} else if opts.GroupName != "" {
			routeErr = opts.Client.SelectProxy(opts.GroupName, cand.node)
			if routeErr == nil {
				groupTouched = true
			}
		}

		item := NodeSpeedResult{
			Node:    cand.node,
			DelayMs: cand.delayMs,
		}
		if routeErr != nil {
			item.Err = fmt.Sprintf("switch route: %v", routeErr)
		} else {
			dl, err := measureFn(ctx, api.DownloadTestOptions{
				MixedPort: opts.MixedPort,
				URL:       opts.URL,
				MaxBytes:  maxBytes,
				Timeout:   timeout,
			})
			if err != nil {
				if dl != nil {
					item.BytesRead = dl.BytesRead
					item.DurationMs = dl.DurationMs
					item.TTFBMs = dl.TTFBMs
				}
				item.Err = err.Error()
			} else if dl != nil {
				item.BytesRead = dl.BytesRead
				item.DurationMs = dl.DurationMs
				item.TTFBMs = dl.TTFBMs
				item.BytesPerSec = dl.BytesPerSec
				item.MBPerSec = dl.MBPerSec
				item.Mbps = dl.Mbps
				item.OK = true
				succeeded++
			}
		}

		results = append(results, item)
		if opts.OnProgress != nil {
			opts.OnProgress(i+1, len(selected), item)
		}
	}

	// Restore daemon mode and GLOBAL selection before applying any permanent group switch.
	restoreRouting()

	sort.SliceStable(results, func(i, j int) bool {
		if results[i].OK != results[j].OK {
			return results[i].OK
		}
		if results[i].BytesPerSec != results[j].BytesPerSec {
			return results[i].BytesPerSec > results[j].BytesPerSec
		}
		return results[i].DelayMs < results[j].DelayMs
	})

	report := &SpeedBenchmarkReport{
		Group:          opts.GroupName,
		TestedLatency:  len(opts.Candidates),
		AliveLatency:   len(alive),
		TestedDownload: len(results),
		Succeeded:      succeeded,
		Results:        results,
	}

	if len(results) > 0 && results[0].OK {
		best := results[0]
		report.Best = &best
		if opts.SwitchBest && opts.GroupName != "" {
			if err := opts.Client.SelectProxy(opts.GroupName, best.Node); err != nil {
				return report, fmt.Errorf("switch %q to %q: %w", opts.GroupName, best.Node, err)
			}
			_ = opts.Client.CloseAllConnections()
			report.Switched = true
		}
	} else if ctx.Err() != nil {
		return report, ctx.Err()
	} else if opts.SwitchBest {
		if groupTouched && origGroupNow != "" && opts.GroupName != "" {
			_ = opts.Client.SelectProxy(opts.GroupName, origGroupNow)
		}
		return report, fmt.Errorf("all %d download speed probes failed", len(results))
	}

	return report, nil
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
