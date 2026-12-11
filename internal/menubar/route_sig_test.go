package menubar

import (
	"testing"

	"github.com/0xfelixli/manta/internal/api"
)

func TestBuildRouteSignatureDetectsChanges(t *testing.T) {
	baseProxies := func() map[string]api.ProxyInfo {
		return map[string]api.ProxyInfo{
			"GLOBAL": {Type: "Selector", Now: "PROXY"},
			"PROXY":  {Type: "Selector", Now: "AUTO"},
			"AUTO":   {Type: "URLTest", Now: "JP-01"},
			"AI":     {Type: "Selector", Now: "US-01"},
			"JP-01":  {Type: "Shadowsocks"},
			"US-01":  {Type: "Shadowsocks"},
			"US-02":  {Type: "Shadowsocks"},
		}
	}

	p1 := baseProxies()
	sig1 := buildRouteSignature("rule", "PROXY", []string{"AI"}, p1)

	// Identical state produces identical signature
	if sigSame := buildRouteSignature("rule", "PROXY", []string{"AI"}, baseProxies()); sigSame != sig1 {
		t.Fatalf("expected identical signature, got %q vs %q", sigSame, sig1)
	}

	// Mode change changes signature
	if sigMode := buildRouteSignature("global", "PROXY", []string{"AI"}, baseProxies()); sigMode == sig1 {
		t.Fatalf("expected mode change to alter signature: %q", sigMode)
	}

	// Primary node change changes signature
	pPrimary := baseProxies()
	pPrimary["PROXY"] = api.ProxyInfo{Type: "Selector", Now: "US-02"}
	if sigPrimary := buildRouteSignature("rule", "PROXY", []string{"AI"}, pPrimary); sigPrimary == sig1 {
		t.Fatalf("expected primary node change to alter signature: %q", sigPrimary)
	}

	// Nested URLTest leaf node change changes signature even though PROXY.Now is still AUTO
	pLeaf := baseProxies()
	pLeaf["AUTO"] = api.ProxyInfo{Type: "URLTest", Now: "US-02"}
	if sigLeaf := buildRouteSignature("rule", "PROXY", []string{"AI"}, pLeaf); sigLeaf == sig1 {
		t.Fatalf("expected nested URLTest leaf change to alter signature: %q", sigLeaf)
	}

	// Extra policy group change changes signature
	pExtra := baseProxies()
	pExtra["AI"] = api.ProxyInfo{Type: "Selector", Now: "US-02"}
	if sigExtra := buildRouteSignature("rule", "PROXY", []string{"AI"}, pExtra); sigExtra == sig1 {
		t.Fatalf("expected policy group change to alter signature: %q", sigExtra)
	}
}
