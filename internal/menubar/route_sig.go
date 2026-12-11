package menubar

import (
	"strings"

	"github.com/0xfelixli/manta/internal/api"
)

// resolveLeafNode follows nested proxy group selections (Selector/URLTest/Fallback)
// down to the active leaf node name, guarding against cycles.
func resolveLeafNode(proxies map[string]api.ProxyInfo, name string) string {
	cur := name
	seen := make(map[string]bool, 4)
	for cur != "" && !seen[cur] {
		seen[cur] = true
		p, ok := proxies[cur]
		if !ok || p.Now == "" {
			return cur
		}
		cur = p.Now
	}
	return cur
}

// buildRouteSignature produces a deterministic fingerprint of the active routing state
// (mode, primary group selection, extra policy group selections, and GLOBAL selection)
// so the menubar can detect external or in-menu routing changes and refresh the exit IP.
func buildRouteSignature(mode, primaryName string, others []string, proxies map[string]api.ProxyInfo) string {
	var b strings.Builder
	b.WriteString("mode=")
	b.WriteString(strings.ToLower(strings.TrimSpace(mode)))

	if g, ok := proxies["GLOBAL"]; ok {
		b.WriteString("|GLOBAL=")
		b.WriteString(g.Now)
		if leaf := resolveLeafNode(proxies, g.Now); leaf != g.Now {
			b.WriteString("->")
			b.WriteString(leaf)
		}
	}

	if primaryName != "" {
		p := proxies[primaryName]
		b.WriteString("|primary:")
		b.WriteString(primaryName)
		b.WriteString("=")
		b.WriteString(p.Now)
		if leaf := resolveLeafNode(proxies, p.Now); leaf != p.Now {
			b.WriteString("->")
			b.WriteString(leaf)
		}
	}

	for _, name := range others {
		p := proxies[name]
		b.WriteString("|")
		b.WriteString(name)
		b.WriteString("=")
		b.WriteString(p.Now)
		if leaf := resolveLeafNode(proxies, p.Now); leaf != p.Now {
			b.WriteString("->")
			b.WriteString(leaf)
		}
	}

	return b.String()
}
