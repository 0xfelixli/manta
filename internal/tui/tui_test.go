package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	zone "github.com/lrstanley/bubblezone"

	"github.com/0xfelixli/manta/internal/api"
	"github.com/0xfelixli/manta/internal/config"
	"github.com/0xfelixli/manta/internal/diag"
)

func newTestModel() model {
	zone.NewGlobal()
	cfg := config.DefaultConfig()
	cfg.ActiveProfile = "main"
	cfg.Profiles["main"] = config.ProfileMeta{
		URL:       "https://sub.example.com/secret?token=abc",
		UpdatedAt: time.Now(),
		Upload:    1 << 30,
		Download:  4 << 30,
		Total:     100 << 30,
		Expire:    time.Now().Add(30 * 24 * time.Hour).Unix(),
	}
	m := newModel(cfg, nil, api.NewClient("127.0.0.1:9090", ""))
	m.online = true
	m.version = "v1.19.34"
	m.mode = "rule"
	m.width = 130
	m.height = 36
	m.syncSizes()
	return m
}

func TestRenderAllFiveTabsAtNarrowAndWideSizes(t *testing.T) {
	m := newTestModel()
	defer zone.Close()

	tabs := []struct {
		tab   tabView
		token string
	}{
		{tabDashboard, "Controls & Core"},
		{tabProxies, "Test Node"},
		{tabProfiles, "Subscriptions"},
		{tabDiagnostics, "Split-Exit Routing"},
		{tabSettings, "Core & Network"},
	}

	for _, sz := range [][2]int{{80, 24}, {130, 36}} {
		m.width = sz[0]
		m.height = sz[1]
		m.syncSizes()
		for _, tc := range tabs {
			m.activeTab = tc.tab
			out := m.View()
			if !strings.Contains(out, tc.token) {
				t.Errorf("size %dx%d tab %d missing expected content %q", sz[0], sz[1], tc.tab, tc.token)
			}
			// All 5 tab numbers should appear in header
			for _, num := range []string{"1 ", "2 ", "3 ", "4 ", "5 "} {
				if !strings.Contains(out, num) {
					t.Errorf("size %dx%d tab %d missing nav tab prefix %q", sz[0], sz[1], tc.tab, num)
				}
			}
		}
	}
}

func TestProfileModalCapturesGlobalKeys(t *testing.T) {
	m := newTestModel()
	defer zone.Close()
	m.activeTab = tabProfiles
	_ = m.openAddProfileModal()

	for _, r := range []rune{'q', '1', 'a', 'u'} {
		next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = next.(model)
		if cmd != nil {
			// Verify no quit message is emitted by typing 'q'
			msg := cmd()
			if _, isQuit := msg.(tea.QuitMsg); isQuit {
				t.Fatalf("typing %q inside profile modal triggered tea.Quit", r)
			}
		}
		if m.activeTab != tabProfiles || !m.profileAddOpen {
			t.Fatalf("typing %q closed modal or switched tab (tab=%d open=%v)", r, m.activeTab, m.profileAddOpen)
		}
	}
	if m.profileNameInput.Value() != "q1au" {
		t.Fatalf("expected input value %q, got %q", "q1au", m.profileNameInput.Value())
	}
}

func TestDiagnosticsTabRendersIssuesAndRotatingIP(t *testing.T) {
	m := newTestModel()
	defer zone.Close()
	m.activeTab = tabDiagnostics
	m.exitIP = &api.ExitIPInfo{
		IP:          "54.238.103.4",
		Country:     "Japan",
		City:        "Tokyo",
		CountryCode: "JP",
		ISP:         "Amazon.com, Inc.",
	}
	m.diagReport = &diag.Report{
		Mode:             "rule",
		StaleConns:       2,
		StaleConnSamples: []string{"gemini.google.com (Google -> KR-N-3)"},
		SplitIssues: []diag.SplitRoutingIssue{
			{
				Family:   "Google / Gemini",
				Severity: diag.SeverityHigh,
				Routes: []diag.DomainRoute{
					{Domain: "gemini.google.com", TopGroup: "AI", LeafNode: "JP-01", Source: "rule"},
					{Domain: "www.google.com", TopGroup: "PROXY", LeafNode: "JP-02", Source: "rule"},
				},
				DistinctLeaves:  []string{"JP-01", "JP-02"},
				AlignTargetNode: "JP-01",
				AlignGroups:     []string{"AI", "PROXY"},
				SuggestedRules:  []string{"DOMAIN-SUFFIX,google.com,AI"},
			},
		},
		DynamicIssues: []diag.DynamicGroupIssue{
			{
				TopGroup:     "AI",
				TopType:      "Selector",
				DynamicGroup: "Auto",
				DynamicType:  "URLTest",
				Chain:        []string{"AI", "Auto", "JP-01"},
				LeafNode:     "JP-01",
				Severity:     diag.SeverityWarn,
				CanPin:       true,
			},
		},
		IPRisk: diag.ClassifyIPRisk(m.exitIP),
	}
	m.ipProbe = &api.ExitStabilityReport{
		Samples:   4,
		Succeeded: 4,
		UniqueIPs: []string{"54.238.103.4", "13.115.205.28"},
		Endpoint:  "https://api.ipify.org",
		Rotating:  true,
		CheckedAt: time.Now(),
	}
	m.aiUnlock = &api.AIUnlockReport{
		CheckedAt: time.Now(),
		Results: []api.ServiceUnlockResult{
			{Service: "Gemini", Available: false, Status: "captcha", Detail: "Google CAPTCHA (/sorry)"},
			{Service: "Claude", Available: true, Status: "ok", LatencyMs: 140, Detail: "API reachable"},
			{Service: "OpenAI", Available: true, Status: "ok", LatencyMs: 155, Detail: "API reachable"},
		},
	}

	for _, sz := range [][2]int{{80, 24}, {130, 36}} {
		m.width = sz[0]
		m.height = sz[1]
		m.syncSizes()
		out := m.View()
		wants := []string{
			"Auto Optimize",
			"Check AI",
			"stale conn(s)",
			"Google / Gemini",
			"URLTest",
			"Pin Leaf",
			"IP rotation detected",
			"54.238.103.4",
			"13.115.205.28",
			"Gemini",
			"Claude",
			"OpenAI",
		}
		if sz[0] >= 100 {
			wants = append(wants, "Align Groups", "Pin Rule")
		}
		for _, want := range wants {
			if !strings.Contains(out, want) {
				t.Errorf("size %dx%d Diagnostics view missing %q", sz[0], sz[1], want)
			}
		}
	}
}
