package diag

import (
	"fmt"
	"sort"
	"strings"

	"github.com/0xfelixli/manta/internal/api"
)

// Severity indicates how strongly a finding affects exit-IP consistency.
type Severity string

const (
	SeverityOK   Severity = "ok"
	SeverityInfo Severity = "info"
	SeverityWarn Severity = "warn"
	SeverityHigh Severity = "high"
)

// DomainRoute captures the resolved outbound path for a single domain.
type DomainRoute struct {
	Domain   string   `json:"domain"`
	Rule     string   `json:"rule"`
	TopGroup string   `json:"top_group"`
	Chain    []string `json:"chain"`
	LeafNode string   `json:"leaf_node"`
	Source   string   `json:"source"` // "rule" or "live"
}

// SplitRoutingIssue reports domains in a session-affinity family exiting via different nodes.
type SplitRoutingIssue struct {
	Family          string        `json:"family"`
	Severity        Severity      `json:"severity"`
	Routes          []DomainRoute `json:"routes"`
	DistinctLeaves  []string      `json:"distinct_leaves"`
	Summary         string        `json:"summary"`
	AlignTargetNode string        `json:"align_target_node,omitempty"`
	AlignGroups     []string      `json:"align_groups,omitempty"`
	SuggestedRules  []string      `json:"suggested_rules,omitempty"`
}

// DynamicGroupIssue reports a proxy group whose active chain passes through an auto-switching group.
type DynamicGroupIssue struct {
	TopGroup     string   `json:"top_group"`
	TopType      string   `json:"top_type"`
	DynamicGroup string   `json:"dynamic_group"`
	DynamicType  string   `json:"dynamic_type"` // "LoadBalance", "URLTest", "Fallback"
	Chain        []string `json:"chain"`
	LeafNode     string   `json:"leaf_node"`
	Severity     Severity `json:"severity"`
	CanPin       bool     `json:"can_pin"`
	Summary      string   `json:"summary"`
}

// IPRiskInfo classifies whether the current exit IP belongs to a datacenter/cloud ISP.
type IPRiskInfo struct {
	IP         string `json:"ip"`
	ISP        string `json:"isp"`
	Datacenter bool   `json:"datacenter"`
	Provider   string `json:"provider,omitempty"`
	Note       string `json:"note"`
}

// Report aggregates passive routing and proxy-group diagnostics.
type Report struct {
	Mode          string              `json:"mode"`
	SplitIssues   []SplitRoutingIssue `json:"split_issues,omitempty"`
	DynamicIssues []DynamicGroupIssue `json:"dynamic_issues,omitempty"`
	IPRisk        *IPRiskInfo         `json:"ip_risk,omitempty"`
}

// RoutingIssueCount returns the count of high/warn routing and dynamic-group issues.
func (r *Report) RoutingIssueCount() int {
	if r == nil {
		return 0
	}
	count := 0
	for _, s := range r.SplitIssues {
		if s.Severity == SeverityHigh || s.Severity == SeverityWarn {
			count++
		}
	}
	for _, d := range r.DynamicIssues {
		if d.Severity == SeverityHigh || d.Severity == SeverityWarn {
			count++
		}
	}
	return count
}

// TotalWarnings returns RoutingIssueCount (and counts high/warn findings).
func (r *Report) TotalWarnings() int {
	return r.RoutingIssueCount()
}

type domainFamily struct {
	Name         string
	ProbeDomains []string
	LiveSuffixes []string
	UnifyDomains []string
	PrimaryHost  string
}

var builtinFamilies = []domainFamily{
	{
		Name:         "Google / Gemini",
		ProbeDomains: []string{"gemini.google.com", "www.google.com", "accounts.google.com"},
		LiveSuffixes: []string{".google.com", "google.com", ".googleapis.com"},
		UnifyDomains: []string{"google.com"},
		PrimaryHost:  "gemini.google.com",
	},
	{
		Name:         "OpenAI / ChatGPT",
		ProbeDomains: []string{"chatgpt.com", "auth.openai.com", "api.openai.com"},
		LiveSuffixes: []string{"chatgpt.com", ".chatgpt.com", "openai.com", ".openai.com"},
		UnifyDomains: []string{"openai.com", "chatgpt.com"},
		PrimaryHost:  "chatgpt.com",
	},
	{
		Name:         "Claude / Anthropic",
		ProbeDomains: []string{"claude.ai", "api.anthropic.com"},
		LiveSuffixes: []string{"claude.ai", ".claude.ai", "anthropic.com", ".anthropic.com"},
		UnifyDomains: []string{"claude.ai", "anthropic.com"},
		PrimaryHost:  "claude.ai",
	},
}

// Analyze runs all passive routing, group stability, and IP risk checks.
func Analyze(mode string, rules []api.RuleItem, proxies map[string]api.ProxyInfo, conns []api.ConnectionItem, exitIP *api.ExitIPInfo) *Report {
	return &Report{
		Mode:          mode,
		SplitIssues:   CheckSplitRouting(mode, rules, proxies, conns),
		DynamicIssues: CheckGroupStability(proxies),
		IPRisk:        ClassifyIPRisk(exitIP),
	}
}

// ResolveProxyChain walks a proxy or group name down its active Now pointers to the final leaf node.
func ResolveProxyChain(start string, proxies map[string]api.ProxyInfo) (chain []string, leaf string) {
	if start == "" {
		return nil, ""
	}
	seen := make(map[string]bool)
	cur := start
	for cur != "" && !seen[cur] && len(chain) < 12 {
		seen[cur] = true
		chain = append(chain, cur)
		p, ok := proxies[cur]
		if !ok {
			return chain, cur
		}
		if p.Type == "LoadBalance" && p.Now == "" {
			return chain, p.Name
		}
		if p.Now == "" {
			return chain, cur
		}
		cur = p.Now
	}
	if len(chain) == 0 {
		return nil, ""
	}
	return chain, chain[len(chain)-1]
}

func isDynamicGroupType(t string) bool {
	return t == "LoadBalance" || t == "URLTest" || t == "Fallback"
}

func severityForDynamicType(t string) Severity {
	switch t {
	case "LoadBalance":
		return SeverityHigh
	case "URLTest":
		return SeverityWarn
	case "Fallback":
		return SeverityInfo
	default:
		return SeverityInfo
	}
}

func severityRank(s Severity) int {
	switch s {
	case SeverityHigh:
		return 0
	case SeverityWarn:
		return 1
	case SeverityInfo:
		return 2
	default:
		return 3
	}
}

// CheckGroupStability inspects all proxy groups for direct or nested LoadBalance, URLTest, or Fallback groups.
func CheckGroupStability(proxies map[string]api.ProxyInfo) []DynamicGroupIssue {
	var issues []DynamicGroupIssue
	for name, top := range proxies {
		if name == "GLOBAL" {
			continue
		}
		if top.Type != "Selector" && !isDynamicGroupType(top.Type) {
			continue
		}
		chain, leaf := ResolveProxyChain(name, proxies)
		var dynName, dynType string
		for _, hop := range chain {
			if p, ok := proxies[hop]; ok && isDynamicGroupType(p.Type) {
				dynName = p.Name
				dynType = p.Type
				break
			}
		}
		if dynName == "" {
			continue
		}
		sev := severityForDynamicType(dynType)
		canPin := top.Type == "Selector" && leaf != "" && leaf != top.Now && sliceContains(top.All, leaf)
		summary := fmt.Sprintf("%s uses %s (%s)", top.Name, dynName, dynType)
		if dynName == top.Name {
			summary = fmt.Sprintf("%s is a %s group (auto-switches exit)", top.Name, dynType)
		}
		if dynType == "LoadBalance" {
			summary += " — splits requests across multiple IPs"
		} else if dynType == "URLTest" {
			summary += " — may switch exit after periodic latency checks"
		}
		issues = append(issues, DynamicGroupIssue{
			TopGroup:     top.Name,
			TopType:      top.Type,
			DynamicGroup: dynName,
			DynamicType:  dynType,
			Chain:        chain,
			LeafNode:     leaf,
			Severity:     sev,
			CanPin:       canPin,
			Summary:      summary,
		})
	}
	sort.Slice(issues, func(i, j int) bool {
		ri, rj := severityRank(issues[i].Severity), severityRank(issues[j].Severity)
		if ri != rj {
			return ri < rj
		}
		return issues[i].TopGroup < issues[j].TopGroup
	})
	return issues
}

func normalizeRuleType(t string) string {
	t = strings.ToUpper(strings.TrimSpace(t))
	t = strings.ReplaceAll(t, "-", "")
	t = strings.ReplaceAll(t, "_", "")
	return t
}

// MatchRuleForDomain evaluates mihomo rules in order against a domain and returns the matching rule and target group.
func MatchRuleForDomain(domain string, rules []api.RuleItem) (ruleDesc string, target string) {
	dom := strings.ToLower(strings.TrimSpace(domain))
	for _, r := range rules {
		kind := normalizeRuleType(r.Type)
		payload := strings.ToLower(strings.TrimSpace(r.Payload))
		matched := false
		switch kind {
		case "DOMAIN":
			matched = dom == payload
		case "DOMAINSUFFIX":
			matched = dom == payload || strings.HasSuffix(dom, "."+payload)
		case "DOMAINKEYWORD":
			matched = payload != "" && strings.Contains(dom, payload)
		case "DOMAINWILDCARD":
			matched = matchWildcardDomain(dom, payload)
		case "GEOSITE", "RULESET":
			matched = matchKnownSet(dom, payload)
		case "MATCH", "FINAL":
			matched = true
		}
		if matched {
			desc := r.Type
			if r.Payload != "" {
				desc = r.Type + "," + r.Payload
			}
			return desc, r.Proxy
		}
	}
	return "", ""
}

func matchWildcardDomain(dom, pattern string) bool {
	if pattern == "" {
		return false
	}
	if strings.HasPrefix(pattern, "*.") {
		suf := strings.TrimPrefix(pattern, "*.")
		return strings.HasSuffix(dom, "."+suf)
	}
	if strings.HasPrefix(pattern, "+.") {
		suf := strings.TrimPrefix(pattern, "+.")
		return dom == suf || strings.HasSuffix(dom, "."+suf)
	}
	return dom == pattern
}

func matchKnownSet(dom, payload string) bool {
	switch {
	case strings.Contains(payload, "gemini"):
		return dom == "gemini.google.com" || dom == "generativelanguage.googleapis.com"
	case strings.Contains(payload, "openai") || strings.Contains(payload, "chatgpt"):
		return dom == "chatgpt.com" || strings.HasSuffix(dom, ".chatgpt.com") ||
			dom == "openai.com" || strings.HasSuffix(dom, ".openai.com")
	case strings.Contains(payload, "anthropic") || strings.Contains(payload, "claude"):
		return dom == "claude.ai" || strings.HasSuffix(dom, ".claude.ai") ||
			dom == "anthropic.com" || strings.HasSuffix(dom, ".anthropic.com")
	case payload == "ai" || payload == "aichat" || strings.Contains(payload, "ai-chat") || strings.Contains(payload, "category-ai"):
		return dom == "gemini.google.com" ||
			dom == "chatgpt.com" || strings.HasSuffix(dom, ".chatgpt.com") ||
			dom == "openai.com" || strings.HasSuffix(dom, ".openai.com") ||
			dom == "claude.ai" || strings.HasSuffix(dom, ".claude.ai") ||
			dom == "anthropic.com" || strings.HasSuffix(dom, ".anthropic.com")
	case payload == "google" || strings.HasPrefix(payload, "google-") || strings.HasSuffix(payload, "-google"):
		return dom == "google.com" || strings.HasSuffix(dom, ".google.com") ||
			dom == "googleapis.com" || strings.HasSuffix(dom, ".googleapis.com")
	default:
		return false
	}
}

func hostMatchesFamily(host string, fam domainFamily) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return false
	}
	for _, suf := range fam.LiveSuffixes {
		if strings.HasPrefix(suf, ".") {
			if strings.HasSuffix(h, suf) {
				return true
			}
		} else if h == suf {
			return true
		}
	}
	return false
}

// CheckSplitRouting checks whether related domains within a session-affinity family resolve to different exit nodes.
func CheckSplitRouting(mode string, rules []api.RuleItem, proxies map[string]api.ProxyInfo, conns []api.ConnectionItem) []SplitRoutingIssue {
	if strings.EqualFold(mode, "global") || strings.EqualFold(mode, "direct") {
		return nil
	}

	var issues []SplitRoutingIssue
	for _, fam := range builtinFamilies {
		routeByHost := make(map[string]DomainRoute)
		var orderedHosts []string
		addRoute := func(r DomainRoute) {
			key := strings.ToLower(r.Domain)
			if _, exists := routeByHost[key]; !exists {
				orderedHosts = append(orderedHosts, key)
			}
			routeByHost[key] = r
		}

		for _, dom := range fam.ProbeDomains {
			ruleDesc, target := MatchRuleForDomain(dom, rules)
			if target == "" {
				continue
			}
			chain, leaf := ResolveProxyChain(target, proxies)
			addRoute(DomainRoute{
				Domain:   dom,
				Rule:     ruleDesc,
				TopGroup: target,
				Chain:    chain,
				LeafNode: leaf,
				Source:   "rule",
			})
		}

		// Overlay active connections (mihomo Chains is [leaf, ..., topGroup]).
		for _, c := range conns {
			host := strings.ToLower(strings.TrimSpace(c.Metadata.Host))
			if !hostMatchesFamily(host, fam) || len(c.Chains) == 0 {
				continue
			}
			chain := make([]string, 0, len(c.Chains))
			for i := len(c.Chains) - 1; i >= 0; i-- {
				chain = append(chain, c.Chains[i])
			}
			topGroup := chain[0]
			leaf := chain[len(chain)-1]
			addRoute(DomainRoute{
				Domain:   host,
				Rule:     c.Rule,
				TopGroup: topGroup,
				Chain:    chain,
				LeafNode: leaf,
				Source:   "live",
			})
		}

		var routes []DomainRoute
		var distinctLeaves []string
		seenLeaf := make(map[string]bool)
		for _, h := range orderedHosts {
			r := routeByHost[h]
			if r.LeafNode == "" {
				continue
			}
			routes = append(routes, r)
			if !seenLeaf[r.LeafNode] {
				seenLeaf[r.LeafNode] = true
				distinctLeaves = append(distinctLeaves, r.LeafNode)
			}
		}

		if len(distinctLeaves) <= 1 {
			continue
		}

		alignGroups, alignNode := computeAlignAction(fam, routes, proxies)
		suggestedRules := computeSuggestedRules(fam, routes)
		summary := fmt.Sprintf("%s domains exit via %d different nodes (%s)", fam.Name, len(distinctLeaves), strings.Join(distinctLeaves, " ≠ "))

		issues = append(issues, SplitRoutingIssue{
			Family:          fam.Name,
			Severity:        SeverityHigh,
			Routes:          routes,
			DistinctLeaves:  distinctLeaves,
			Summary:         summary,
			AlignTargetNode: alignNode,
			AlignGroups:     alignGroups,
			SuggestedRules:  suggestedRules,
		})
	}
	return issues
}

func computeAlignAction(fam domainFamily, routes []DomainRoute, proxies map[string]api.ProxyInfo) (groups []string, targetNode string) {
	seenGroup := make(map[string]bool)
	for _, r := range routes {
		if r.TopGroup == "" || seenGroup[r.TopGroup] {
			continue
		}
		p, ok := proxies[r.TopGroup]
		if !ok || p.Type != "Selector" {
			return nil, ""
		}
		seenGroup[r.TopGroup] = true
		groups = append(groups, r.TopGroup)
	}
	if len(groups) < 2 {
		return nil, ""
	}

	// Prefer the leaf currently used by the family's primary AI/app host.
	var candidates []string
	for _, r := range routes {
		if strings.EqualFold(r.Domain, fam.PrimaryHost) && r.LeafNode != "" {
			candidates = append(candidates, r.LeafNode)
		}
	}
	for _, r := range routes {
		if r.LeafNode != "" && !sliceContains(candidates, r.LeafNode) {
			candidates = append(candidates, r.LeafNode)
		}
	}

	for _, cand := range candidates {
		allHave := true
		for _, g := range groups {
			p := proxies[g]
			if !sliceContains(p.All, cand) {
				allHave = false
				break
			}
		}
		if allHave {
			return groups, cand
		}
	}
	return nil, ""
}

func computeSuggestedRules(fam domainFamily, routes []DomainRoute) []string {
	targetGroup := ""
	for _, r := range routes {
		if strings.EqualFold(r.Domain, fam.PrimaryHost) {
			if r.TopGroup != "" && !strings.EqualFold(r.TopGroup, "DIRECT") && !strings.EqualFold(r.TopGroup, "REJECT") {
				targetGroup = r.TopGroup
			}
			break
		}
	}
	if targetGroup == "" {
		for _, r := range routes {
			if r.TopGroup != "" && !strings.EqualFold(r.TopGroup, "DIRECT") && !strings.EqualFold(r.TopGroup, "REJECT") {
				targetGroup = r.TopGroup
				break
			}
		}
	}
	if targetGroup == "" {
		return nil
	}
	out := make([]string, 0, len(fam.UnifyDomains))
	for _, dom := range fam.UnifyDomains {
		out = append(out, fmt.Sprintf("DOMAIN-SUFFIX,%s,%s", dom, targetGroup))
	}
	return out
}

// ClassifyIPRisk checks if an exit IP belongs to a well-known cloud/datacenter ISP.
func ClassifyIPRisk(info *api.ExitIPInfo) *IPRiskInfo {
	if info == nil || info.IP == "" {
		return nil
	}
	ispLower := strings.ToLower(info.ISP)
	providers := []struct {
		needle string
		label  string
	}{
		{"amazon", "AWS"},
		{"aws", "AWS"},
		{"google cloud", "Google Cloud"},
		{"microsoft", "Azure"},
		{"azure", "Azure"},
		{"digitalocean", "DigitalOcean"},
		{"oracle", "Oracle Cloud"},
		{"alibaba", "Alibaba Cloud"},
		{"aliyun", "Alibaba Cloud"},
		{"tencent", "Tencent Cloud"},
		{"vultr", "Vultr"},
		{"linode", "Linode/Akamai"},
		{"akamai", "Akamai"},
		{"hetzner", "Hetzner"},
		{"ovh", "OVH"},
		{"choopa", "Choopa/Vultr"},
		{"leaseweb", "Leaseweb"},
		{"cloudflare", "Cloudflare"},
		{"datacenter", "Datacenter"},
		{"hosting", "Hosting"},
	}
	for _, p := range providers {
		if strings.Contains(ispLower, p.needle) {
			return &IPRiskInfo{
				IP:         info.IP,
				ISP:        info.ISP,
				Datacenter: true,
				Provider:   p.label,
				Note:       fmt.Sprintf("Cloud/Datacenter IP (%s) — higher CAPTCHA risk on Google/Gemini", p.label),
			}
		}
	}
	return &IPRiskInfo{
		IP:         info.IP,
		ISP:        info.ISP,
		Datacenter: false,
		Note:       "Non-cloud ISP (lower automated traffic risk)",
	}
}

func sliceContains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
