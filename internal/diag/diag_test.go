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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestCheckSplitRouting_GoogleGemini(t *testing.T) {
	proxies := map[string]api.ProxyInfo{
		"🤖AI网站": {
			Name: "🤖AI网站",
			Type: "Selector",
			Now:  "🇯🇵AWS日本01",
			All:  []string{"🇯🇵AWS日本01", "🇯🇵AWS日本02"},
		},
		"🚀节点选择": {
			Name: "🚀节点选择",
			Type: "Selector",
			Now:  "🇯🇵AWS日本02",
			All:  []string{"🇯🇵AWS日本01", "🇯🇵AWS日本02"},
		},
		"🇯🇵AWS日本01": {Name: "🇯🇵AWS日本01", Type: "Shadowsocks"},
		"🇯🇵AWS日本02": {Name: "🇯🇵AWS日本02", Type: "Shadowsocks"},
	}

	rules := []api.RuleItem{
		{Type: "DomainSuffix", Payload: "gemini.google.com", Proxy: "🤖AI网站"},
		{Type: "RULE-SET", Payload: "category-ai-!cn", Proxy: "🤖AI网站"},
		{Type: "Match", Payload: "", Proxy: "🚀节点选择"},
	}

	issues := CheckSplitRouting("rule", rules, proxies, nil)
	if len(issues) == 0 {
		t.Fatalf("expected split routing issue for Google / Gemini, got none")
	}

	var googleIssue *SplitRoutingIssue
	for i := range issues {
		if issues[i].Family == "Google / Gemini" {
			googleIssue = &issues[i]
			break
		}
	}
	if googleIssue == nil {
		t.Fatalf("expected Google / Gemini issue, got %+v", issues)
	}
	if len(googleIssue.DistinctLeaves) != 2 {
		t.Fatalf("expected 2 distinct leaves, got %v", googleIssue.DistinctLeaves)
	}
	if googleIssue.AlignTargetNode != "🇯🇵AWS日本01" {
		t.Fatalf("expected AlignTargetNode 🇯🇵AWS日本01, got %q", googleIssue.AlignTargetNode)
	}
	if len(googleIssue.AlignGroups) != 2 {
		t.Fatalf("expected 2 AlignGroups, got %v", googleIssue.AlignGroups)
	}
	if len(googleIssue.SuggestedRules) != 1 || googleIssue.SuggestedRules[0] != "DOMAIN-SUFFIX,google.com,🤖AI网站" {
		t.Fatalf("unexpected SuggestedRules: %v", googleIssue.SuggestedRules)
	}
}

func TestCheckSplitRouting_LiveConnectionsAndModes(t *testing.T) {
	proxies := map[string]api.ProxyInfo{
		"🤖AI网站": {Name: "🤖AI网站", Type: "Selector", Now: "NodeA", All: []string{"NodeA", "NodeB"}},
		"🚀节点选择": {Name: "🚀节点选择", Type: "Selector", Now: "NodeA", All: []string{"NodeA", "NodeB"}},
		"NodeA":  {Name: "NodeA", Type: "Trojan"},
		"NodeB":  {Name: "NodeB", Type: "Trojan"},
	}
	rules := []api.RuleItem{
		{Type: "DOMAIN-SUFFIX", Payload: "google.com", Proxy: "🚀节点选择"},
	}

	// Same leaf via static rules -> no split
	if got := CheckSplitRouting("rule", rules, proxies, nil); len(got) != 0 {
		t.Fatalf("expected no split when both resolve to NodeA, got %+v", got)
	}

	// Live connection shows www.google.com actually exited via NodeB (Chains: [leaf, ..., topGroup])
	conns := []api.ConnectionItem{
		{
			Rule:   "Match",
			Chains: []string{"NodeB", "🚀节点选择"},
		},
	}
	conns[0].Metadata.Host = "www.google.com"

	got := CheckSplitRouting("rule", rules, proxies, conns)
	if len(got) != 1 || got[0].Family != "Google / Gemini" {
		t.Fatalf("expected live connection split issue, got %+v", got)
	}

	// Global and Direct modes should suppress split-routing checks
	if got := CheckSplitRouting("global", rules, proxies, conns); len(got) != 0 {
		t.Fatalf("expected no split issues in global mode, got %+v", got)
	}
	if got := CheckSplitRouting("direct", rules, proxies, conns); len(got) != 0 {
		t.Fatalf("expected no split issues in direct mode, got %+v", got)
	}
}

func TestCheckGroupStability_NestedAndCycleSafe(t *testing.T) {
	proxies := map[string]api.ProxyInfo{
		"🤖AI网站": {
			Name: "🤖AI网站",
			Type: "Selector",
			Now:  "♻️自动选择",
			All:  []string{"♻️自动选择", "Node1", "Node2"},
		},
		"🚀节点选择": {
			Name: "🚀节点选择",
			Type: "Selector",
			Now:  "⚖️负载均衡",
			All:  []string{"⚖️负载均衡"}, // Node1 is NOT directly in All -> CanPin must be false
		},
		"♻️自动选择": {
			Name: "♻️自动选择",
			Type: "URLTest",
			Now:  "Node1",
			All:  []string{"Node1", "Node2"},
		},
		"⚖️负载均衡": {
			Name: "⚖️负载均衡",
			Type: "LoadBalance",
			Now:  "",
			All:  []string{"Node1", "Node2"},
		},
		// Unused standalone helper group in the profile (not referenced by any rule or Selector)
		"[JP]日本节点": {
			Name: "[JP]日本节点",
			Type: "URLTest",
			Now:  "Node2",
			All:  []string{"Node2"},
		},
		// Cycle guard test
		"LoopA": {Name: "LoopA", Type: "Selector", Now: "LoopB", All: []string{"LoopB"}},
		"LoopB": {Name: "LoopB", Type: "Selector", Now: "LoopA", All: []string{"LoopA"}},
		"Node1": {Name: "Node1", Type: "VMess"},
		"Node2": {Name: "Node2", Type: "VMess"},
	}

	rules := []api.RuleItem{
		{Type: "DomainSuffix", Payload: "openai.com", Proxy: "🤖AI网站"},
		{Type: "Match", Payload: "", Proxy: "🚀节点选择"},
	}

	issues := CheckGroupStability("rule", rules, proxies)
	if len(issues) != 2 {
		t.Fatalf("expected exactly 2 active dynamic group issues (ignoring unused [JP]日本节点), got %+v", issues)
	}
	if issues[0].Severity != SeverityHigh {
		t.Fatalf("expected LoadBalance high severity sorted first, got %+v", issues[0])
	}

	var foundAI, foundMain bool
	for _, iss := range issues {
		if iss.TopGroup == "[JP]日本节点" {
			t.Fatalf("unused helper group [JP]日本节点 should not be flagged")
		}
		if iss.TopGroup == "🤖AI网站" {
			foundAI = true
			if !iss.CanPin || iss.LeafNode != "Node1" || iss.DynamicType != "URLTest" {
				t.Fatalf("unexpected AI group issue: %+v", iss)
			}
		}
		if iss.TopGroup == "🚀节点选择" {
			foundMain = true
			if iss.CanPin {
				t.Fatalf("expected CanPin=false when leaf is not in Selector.All: %+v", iss)
			}
		}
	}
	if !foundAI || !foundMain {
		t.Fatalf("expected both AI and main selector issues, got %+v", issues)
	}
}

func TestStaleConnectionsExcludedFromSplitRouting(t *testing.T) {
	proxies := map[string]api.ProxyInfo{
		"🚀节点选择": {
			Name: "🚀节点选择",
			Type: "Selector",
			Now:  "[JP]AWS日本04",
			All:  []string{"[JP]AWS日本04", "[SG]新加坡02"},
		},
		"[JP]AWS日本04": {Name: "[JP]AWS日本04", Type: "Trojan"},
		"[SG]新加坡02":   {Name: "[SG]新加坡02", Type: "Trojan"},
	}
	rules := []api.RuleItem{
		{Type: "Match", Payload: "", Proxy: "🚀节点选择"},
	}
	// Stale connection from a previous profile ("Google" group and "KR-N-3" node no longer exist)
	stale := api.ConnectionItem{
		Rule:   "DomainSuffix(google.com)",
		Chains: []string{"KR-N-3", "Google"},
	}
	stale.Metadata.Host = "gemini.google.com"

	rep := Analyze("rule", rules, proxies, []api.ConnectionItem{stale}, nil)
	if rep.StaleConns != 1 {
		t.Fatalf("expected StaleConns=1, got %d", rep.StaleConns)
	}
	if len(rep.SplitIssues) != 0 {
		t.Fatalf("stale connection should not create SplitIssues pointing to old profile group, got %+v", rep.SplitIssues)
	}
	plan := BuildOptimizePlan(rep, proxies)
	if !plan.CloseConnections {
		t.Fatalf("expected OptimizePlan.CloseConnections=true when stale conns exist")
	}
}

func TestBuildOptimizePlanAndCandidateCleanNodes(t *testing.T) {
	proxies := map[string]api.ProxyInfo{
		"🚀节点选择": {
			Name: "🚀节点选择",
			Type: "Selector",
			Now:  "[JP]AWS日本04",
			All: []string{
				"♻️自动选择",
				"剩余流量：88GB",
				"[JP]AWS日本04",
				"[SG]新加坡专线02",
				"[TW]台湾原生01",
			},
		},
		"♻️自动选择":     {Name: "♻️自动选择", Type: "URLTest", Now: "[TW]台湾原生01", All: []string{"[TW]台湾原生01"}},
		"[JP]AWS日本04": {Name: "[JP]AWS日本04", Type: "Trojan"},
		"[SG]新加坡专线02": {Name: "[SG]新加坡专线02", Type: "Trojan"},
		"[TW]台湾原生01":  {Name: "[TW]台湾原生01", Type: "Trojan"},
	}

	cands := CandidateCleanNodes("🚀节点选择", proxies, nil)
	if len(cands) != 2 || cands[0] != "[SG]新加坡专线02" || cands[1] != "[TW]台湾原生01" {
		t.Fatalf("unexpected clean node candidates: %v", cands)
	}

	rep := &Report{
		StaleConns: 2,
		IPRisk:     ClassifyIPRisk(&api.ExitIPInfo{IP: "54.250.20.68", ISP: "Amazon.com, Inc."}),
	}
	plan := BuildOptimizePlan(rep, proxies)
	if !plan.CloseConnections || !plan.NeedCleanerNode {
		t.Fatalf("expected CloseConnections and NeedCleanerNode true, got %+v", plan)
	}
}

func TestRankNodesForAI_PrefersUnlockedOverFasterBlocked(t *testing.T) {
	client := api.NewClient("http://controller.local", "")
	client.HTTP = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			node, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay"))
			testURL := r.URL.Query().Get("url")
			if strings.Contains(testURL, "gstatic") {
				body := `{"delay":120}`
				if node == "FastBlocked" {
					body = `{"delay":45}`
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(body)),
					Header:     make(http.Header),
				}, nil
			}
			if node == "FastBlocked" {
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Body:       io.NopCloser(strings.NewReader(`{"message":"unexpected status"}`)),
					Header:     make(http.Header),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"delay":180}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	ranked := RankNodesForAI(client, []string{"FastBlocked", "CleanUnlocked"}, 8)
	if len(ranked) != 2 {
		t.Fatalf("expected 2 ranked nodes, got %+v", ranked)
	}
	if ranked[0].Node != "CleanUnlocked" || ranked[0].Score != 3 {
		t.Fatalf("expected CleanUnlocked (score=3) ranked first, got %+v", ranked)
	}
	if ranked[1].Node != "FastBlocked" || ranked[1].Score != 0 {
		t.Fatalf("expected FastBlocked (score=0) ranked second, got %+v", ranked)
	}
}

func TestClassifyIPRisk(t *testing.T) {
	aws := ClassifyIPRisk(&api.ExitIPInfo{IP: "54.238.103.4", ISP: "Amazon.com, Inc."})
	if aws == nil || !aws.Datacenter || aws.Provider != "AWS" {
		t.Fatalf("expected AWS datacenter risk, got %+v", aws)
	}

	res := ClassifyIPRisk(&api.ExitIPInfo{IP: "1.2.3.4", ISP: "NTT Communications"})
	if res == nil || res.Datacenter {
		t.Fatalf("expected non-datacenter ISP, got %+v", res)
	}
}

func TestSelectAndVerifyAINode_FallsBackOnCaptcha(t *testing.T) {
	var (
		mu             sync.Mutex
		selectedNode   string
		closedConns    int
		flushedFakeIP  int
	)

	client := api.NewClient("http://controller.local", "")
	client.HTTP = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/proxies":
				body := `{"proxies":{"🚀节点选择":{"name":"🚀节点选择","type":"Selector","now":"NodeCaptcha","all":["NodeCaptcha","NodeClean"]}}}`
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/delay"):
				node, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay"))
				delay := 120
				if node == "NodeCaptcha" {
					delay = 60 // Faster, so ranked first
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"delay":` + strings.TrimSpace(string(mustJSON(delay))) + `}`)),
					Header:     make(http.Header),
				}, nil
			case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/proxies/"):
				var payload struct {
					Name string `json:"name"`
				}
				_ = json.NewDecoder(r.Body).Decode(&payload)
				mu.Lock()
				selectedNode = payload.Name
				mu.Unlock()
				return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			case r.Method == http.MethodDelete && r.URL.Path == "/connections":
				mu.Lock()
				closedConns++
				mu.Unlock()
				return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			case r.Method == http.MethodPost && r.URL.Path == "/cache/fakeip/flush":
				mu.Lock()
				flushedFakeIP++
				mu.Unlock()
				return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			}
		}),
	}

	probe := func(_ context.Context, _ int) *api.AIUnlockReport {
		mu.Lock()
		cur := selectedNode
		mu.Unlock()
		if cur == "NodeCaptcha" {
			return &api.AIUnlockReport{
				Results: []api.ServiceUnlockResult{
					{Service: "Gemini", Available: false, Status: "captcha", Detail: "Google CAPTCHA (/sorry)"},
					{Service: "Claude", Available: true, Status: "ok"},
					{Service: "OpenAI", Available: true, Status: "ok"},
				},
			}
		}
		return &api.AIUnlockReport{
			Results: []api.ServiceUnlockResult{
				{Service: "Gemini", Available: true, Status: "ok"},
				{Service: "Claude", Available: true, Status: "ok"},
				{Service: "OpenAI", Available: true, Status: "ok"},
			},
		}
	}

	chosen, unlock, attempts, err := SelectAndVerifyAINodeWithProbe(
		context.Background(),
		client,
		7890,
		"🚀节点选择",
		nil,
		[]string{"NodeCaptcha", "NodeClean"},
		probe,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if chosen == nil || chosen.Node != "NodeClean" {
		t.Fatalf("expected fallback to NodeClean, got %+v", chosen)
	}
	if attempts != 2 {
		t.Fatalf("expected 2 verification attempts, got %d", attempts)
	}
	if unlock == nil || !unlock.AllAvailable() {
		t.Fatalf("expected verified unlock report all available, got %+v", unlock)
	}
	if closedConns < 2 || flushedFakeIP < 2 {
		t.Fatalf("expected connections closed and fake-ip flushed on switches, got closed=%d flushed=%d", closedConns, flushedFakeIP)
	}
}

func TestRunAutoOptimize_EndToEnd(t *testing.T) {
	var (
		mu       sync.Mutex
		switched = make(map[string]string)
	)

	proxies := map[string]api.ProxyInfo{
		"🚀节点选择": {
			Name: "🚀节点选择",
			Type: "Selector",
			Now:  "♻️自动选择",
			All:  []string{"♻️自动选择", "[JP]AWS日本01", "[SG]新加坡专线02"},
		},
		"♻️自动选择": {
			Name: "♻️自动选择",
			Type: "URLTest",
			Now:  "[JP]AWS日本01",
			All:  []string{"[JP]AWS日本01", "[SG]新加坡专线02"},
		},
		"[JP]AWS日本01":  {Name: "[JP]AWS日本01", Type: "Trojan"},
		"[SG]新加坡专线02": {Name: "[SG]新加坡专线02", Type: "Trojan"},
	}

	client := api.NewClient("http://controller.local", "")
	client.HTTP = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/proxies":
				b, _ := json.Marshal(map[string]any{"proxies": proxies})
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(b))), Header: make(http.Header)}, nil
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/delay"):
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"delay":95}`)), Header: make(http.Header)}, nil
			case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/proxies/"):
				group, _ := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/proxies/"))
				var payload struct {
					Name string `json:"name"`
				}
				_ = json.NewDecoder(r.Body).Decode(&payload)
				mu.Lock()
				switched[group] = payload.Name
				mu.Unlock()
				return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			case r.Method == http.MethodDelete && r.URL.Path == "/connections":
				return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			case r.Method == http.MethodPost && r.URL.Path == "/cache/fakeip/flush":
				return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			}
		}),
	}

	res, err := RunAutoOptimize(context.Background(), OptimizeOptions{
		Client:    client,
		MixedPort: 7890,
		Mode:      "rule",
		Proxies:   proxies,
		Rules:     []api.RuleItem{{Type: "Match", Proxy: "🚀节点选择"}},
		Connections: []api.ConnectionItem{
			{Rule: "Match", Chains: []string{"OldNode", "OldGroup"}},
		},
		ExitIP:   &api.ExitIPInfo{IP: "54.250.20.68", CountryCode: "JP", ISP: "Amazon.com, Inc."},
		VerifyAI: true,
		ProbeUnlock: func(_ context.Context, _ int) *api.AIUnlockReport {
			return &api.AIUnlockReport{
				Results: []api.ServiceUnlockResult{
					{Service: "Gemini", Available: true, Status: "ok"},
					{Service: "Claude", Available: true, Status: "ok"},
					{Service: "OpenAI", Available: true, Status: "ok"},
				},
			}
		},
		FetchExitIP: func(_ int) (*api.ExitIPInfo, error) {
			return &api.ExitIPInfo{IP: "103.10.20.30", CountryCode: "SG", ISP: "Singtel"}, nil
		},
	})
	if err != nil {
		t.Fatalf("RunAutoOptimize failed: %v", err)
	}
	if !res.Healthy {
		t.Fatalf("expected Healthy=true, got %+v", res)
	}
	if res.StaleConnsCleared != 1 {
		t.Fatalf("expected StaleConnsCleared=1, got %d", res.StaleConnsCleared)
	}
	if res.PinnedGroups != 1 {
		t.Fatalf("expected PinnedGroups=1, got %d", res.PinnedGroups)
	}
	if res.SelectedNode != "[SG]新加坡专线02" {
		t.Fatalf("expected SelectedNode=[SG]新加坡专线02, got %q", res.SelectedNode)
	}
	if res.ExitIP == nil || res.ExitIP.CountryCode != "SG" {
		t.Fatalf("expected refreshed SG exit IP, got %+v", res.ExitIP)
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
