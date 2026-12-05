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

// Report aggregates passive routing, stale connection, and proxy-group diagnostics.
type Report struct {
	Mode             string              `json:"mode"`
	StaleConns       int                 `json:"stale_conns,omitempty"`
	StaleConnSamples []string            `json:"stale_conn_samples,omitempty"`
	SplitIssues      []SplitRoutingIssue `json:"split_issues,omitempty"`
	DynamicIssues    []DynamicGroupIssue `json:"dynamic_issues,omitempty"`
	IPRisk           *IPRiskInfo         `json:"ip_risk,omitempty"`
}

// RoutingIssueCount returns the count of actionable routing, stale-connection, and dynamic-group issues.
func (r *Report) RoutingIssueCount() int {
	if r == nil {
		return 0
	}
	count := 0
	if r.StaleConns > 0 {
		count++
	}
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

// TotalWarnings returns RoutingIssueCount.
func (r *Report) TotalWarnings() int {
	return r.RoutingIssueCount()
}

// SelectAction describes a single Selector group -> node switch.
type SelectAction struct {
	Group  string
	Node   string
	Reason string
}

// OptimizePlan summarizes automated remediation steps derived from a diagnostic Report.
type OptimizePlan struct {
	CloseConnections bool
	PinActions       []SelectAction
	AlignActions     []SelectAction
	RuleActions      []string
	NeedCleanerNode  bool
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

// Analyze runs all passive routing, stale connection, group stability, and IP risk checks.
func Analyze(mode string, rules []api.RuleItem, proxies map[string]api.ProxyInfo, conns []api.ConnectionItem, exitIP *api.ExitIPInfo) *Report {
	staleCount, staleSamples := CheckStaleConnections(proxies, conns)
	return &Report{
		Mode:             mode,
		StaleConns:       staleCount,
		StaleConnSamples: staleSamples,
		SplitIssues:      CheckSplitRouting(mode, rules, proxies, conns),
		DynamicIssues:    CheckGroupStability(mode, rules, proxies),
		IPRisk:           ClassifyIPRisk(exitIP),
	}
}

func isBuiltinTarget(name string) bool {
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE", "GLOBAL":
		return true
	}
	return false
}

func targetExistsInProxies(name string, proxies map[string]api.ProxyInfo) bool {
	if isBuiltinTarget(name) {
		return true
	}
	_, ok := proxies[name]
	return ok
}

// CheckStaleConnections detects active connections referencing groups or nodes missing from the current profile.
func CheckStaleConnections(proxies map[string]api.ProxyInfo, conns []api.ConnectionItem) (count int, samples []string) {
	if len(proxies) == 0 {
		return 0, nil
	}
	for _, c := range conns {
		if len(c.Chains) == 0 {
			continue
		}
		leaf := c.Chains[0]
		top := c.Chains[len(c.Chains)-1]
		if targetExistsInProxies(top, proxies) && targetExistsInProxies(leaf, proxies) {
			continue
		}
		count++
		if len(samples) < 3 {
			host := c.Metadata.Host
			if host == "" {
				host = c.Target()
			}
			samples = append(samples, fmt.Sprintf("%s (%s -> %s)", host, top, leaf))
		}
	}
	return count, samples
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

// CheckGroupStability inspects active proxy groups on routing paths for direct or nested LoadBalance, URLTest, or Fallback groups.
func CheckGroupStability(mode string, rules []api.RuleItem, proxies map[string]api.ProxyInfo) []DynamicGroupIssue {
	if strings.EqualFold(mode, "direct") {
		return nil
	}

	referenced := make(map[string]bool)
	for _, r := range rules {
		if r.Proxy != "" {
			referenced[r.Proxy] = true
		}
	}
	hasRules := len(rules) > 0
	isGlobalMode := strings.EqualFold(mode, "global")

	var issues []DynamicGroupIssue
	for name, top := range proxies {
		if isGlobalMode {
			if name != "GLOBAL" {
				continue
			}
		} else {
			if name == "GLOBAL" {
				continue
			}
			switch {
			case top.Type == "Selector":
				if hasRules && !referenced[name] {
					continue
				}
			case isDynamicGroupType(top.Type):
				if !hasRules || !referenced[name] {
					continue
				}
			default:
				continue
			}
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

		// Overlay active connections belonging to the current profile (ignore stale conns from old profiles).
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
			if len(proxies) > 0 && (!targetExistsInProxies(topGroup, proxies) || !targetExistsInProxies(leaf, proxies)) {
				continue
			}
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
		suggestedRules := computeSuggestedRules(fam, routes, proxies)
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

func computeSuggestedRules(fam domainFamily, routes []DomainRoute, proxies map[string]api.ProxyInfo) []string {
	validGroup := func(g string) bool {
		if g == "" || strings.EqualFold(g, "DIRECT") || strings.EqualFold(g, "REJECT") {
			return false
		}
		if len(proxies) > 0 {
			_, ok := proxies[g]
			return ok
		}
		return true
	}

	targetGroup := ""
	for _, r := range routes {
		if strings.EqualFold(r.Domain, fam.PrimaryHost) && validGroup(r.TopGroup) {
			targetGroup = r.TopGroup
			break
		}
	}
	if targetGroup == "" {
		for _, r := range routes {
			if validGroup(r.TopGroup) {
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

// BuildOptimizePlan builds an ordered remediation plan from passive diagnostic findings.
func BuildOptimizePlan(rep *Report, proxies map[string]api.ProxyInfo) OptimizePlan {
	var plan OptimizePlan
	if rep == nil {
		return plan
	}
	for _, d := range rep.DynamicIssues {
		if d.CanPin {
			plan.PinActions = append(plan.PinActions, SelectAction{
				Group:  d.TopGroup,
				Node:   d.LeafNode,
				Reason: d.DynamicType,
			})
		}
	}
	for _, s := range rep.SplitIssues {
		if s.AlignTargetNode != "" && len(s.AlignGroups) > 0 {
			for _, g := range s.AlignGroups {
				if p, ok := proxies[g]; ok && p.Now == s.AlignTargetNode {
					continue
				}
				plan.AlignActions = append(plan.AlignActions, SelectAction{
					Group:  g,
					Node:   s.AlignTargetNode,
					Reason: s.Family,
				})
			}
		} else if len(s.SuggestedRules) > 0 {
			plan.RuleActions = append(plan.RuleActions, s.SuggestedRules...)
		}
	}
	plan.CloseConnections = rep.StaleConns > 0 || len(plan.PinActions) > 0 || len(plan.AlignActions) > 0 || len(plan.RuleActions) > 0
	plan.NeedCleanerNode = rep.IPRisk != nil && rep.IPRisk.Datacenter
	return plan
}

// CandidateCleanNodes returns up to 12 concrete non-cloud leaf nodes in primaryGroup (preferring nodes shared across sharedGroups).
func CandidateCleanNodes(primaryGroup string, proxies map[string]api.ProxyInfo, sharedGroups []string) []string {
	g, ok := proxies[primaryGroup]
	if !ok || len(g.All) == 0 {
		return nil
	}

	isInfoOrCloud := func(name string) bool {
		if isBuiltinTarget(name) {
			return true
		}
		if p, exists := proxies[name]; exists && len(p.All) > 0 {
			return true
		}
		lower := strings.ToLower(name)
		for _, kw := range []string{
			"剩余", "到期", "套餐", "官网", "重置", "流量", "网址", "邀请", "过期",
			"自动", "均衡", "故障", "url-test", "fallback", "loadbalance",
			"aws", "amazon", "azure", "gcp", "oracle", "digitalocean", "vultr",
		} {
			if strings.Contains(lower, kw) {
				return true
			}
		}
		return false
	}

	var shared, fallback []string
	for _, name := range g.All {
		if name == g.Now || isInfoOrCloud(name) {
			continue
		}
		inAllShared := len(sharedGroups) > 0
		for _, sg := range sharedGroups {
			sp, ok := proxies[sg]
			if !ok || !sliceContains(sp.All, name) {
				inAllShared = false
				break
			}
		}
		if inAllShared {
			shared = append(shared, name)
		} else {
			fallback = append(fallback, name)
		}
	}

	out := shared
	if len(out) == 0 {
		out = fallback
	}
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

func isInfoNode(name string) bool {
	lower := strings.ToLower(name)
	for _, kw := range []string{
		"剩余", "到期", "套餐", "官网", "重置", "流量", "网址", "邀请", "过期",
		"自动", "均衡", "故障", "url-test", "fallback", "loadbalance",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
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

// NodeAIScore captures a proxy node's latency and per-service AI reachability via mihomo's expected-status delay checks.
type NodeAIScore struct {
	Node        string `json:"node"`
	BaseDelayMs int    `json:"base_delay_ms"`
	GeminiOK    bool   `json:"gemini_ok"`
	ClaudeOK    bool   `json:"claude_ok"`
	OpenAIOK    bool   `json:"openai_ok"`
	Score       int    `json:"score"`
	AvgAIMs     int    `json:"avg_ai_ms"`
}

// CheckNodeAIUnlock screens a single proxy node against Gemini, Claude, and OpenAI without switching active groups.
func CheckNodeAIUnlock(client *api.Client, node string) NodeAIScore {
	res := NodeAIScore{Node: node}
	if client == nil || node == "" {
		return res
	}

	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		sum int
		cnt int
	)

	checks := []struct {
		url      string
		expected string
		assign   func(ok bool)
	}{
		{"https://gemini.google.com/app", "200/302", func(ok bool) { res.GeminiOK = ok }},
		{"https://api.anthropic.com/v1/messages", "200/400/401/405", func(ok bool) { res.ClaudeOK = ok }},
		{"https://api.openai.com/v1/models", "200/401", func(ok bool) { res.OpenAIOK = ok }},
	}

	for _, chk := range checks {
		wg.Add(1)
		go func(u, exp string, set func(bool)) {
			defer wg.Done()
			d, err := client.TestDelayWithExpected(node, u, exp, 3500)
			if err == nil && d > 0 {
				mu.Lock()
				set(true)
				res.Score++
				sum += d
				cnt++
				mu.Unlock()
			}
		}(chk.url, chk.expected, chk.assign)
	}
	wg.Wait()

	if cnt > 0 {
		res.AvgAIMs = sum / cnt
	}
	return res
}

// RankNodesForAI benchmarks candidate nodes, takes the fastest maxScreen alive nodes,
// and ranks them by AI unlock score (descending) then average AI latency (ascending).
func RankNodesForAI(client *api.Client, candidates []string, maxScreen int) []NodeAIScore {
	if client == nil || len(candidates) == 0 {
		return nil
	}
	if maxScreen <= 0 {
		maxScreen = 8
	}

	type baseRes struct {
		node string
		ms   int
	}
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		alive    []baseRes
		allAlive []baseRes
	)
	sem := make(chan struct{}, 8)
	for _, c := range candidates {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ms, err := client.TestDelay(name, "http://www.gstatic.com/generate_204", 2500)
			if err == nil && ms > 0 {
				mu.Lock()
				allAlive = append(allAlive, baseRes{node: name, ms: ms})
				if ms < 1500 {
					alive = append(alive, baseRes{node: name, ms: ms})
				}
				mu.Unlock()
			}
		}(c)
	}
	wg.Wait()

	if len(alive) == 0 {
		alive = allAlive
	}
	if len(alive) == 0 {
		return nil
	}
	sort.Slice(alive, func(i, j int) bool {
		return alive[i].ms < alive[j].ms
	})
	if len(alive) > maxScreen {
		alive = alive[:maxScreen]
	}

	scored := make([]NodeAIScore, len(alive))
	var wg2 sync.WaitGroup
	sem2 := make(chan struct{}, 4)
	for i, item := range alive {
		wg2.Add(1)
		go func(idx int, b baseRes) {
			defer wg2.Done()
			sem2 <- struct{}{}
			defer func() { <-sem2 }()
			s := CheckNodeAIUnlock(client, b.node)
			s.BaseDelayMs = b.ms
			scored[idx] = s
		}(i, item)
	}
	wg2.Wait()

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].Score != scored[j].Score {
			return scored[i].Score > scored[j].Score
		}
		li, lj := scored[i].AvgAIMs, scored[j].AvgAIMs
		if li == 0 {
			li = scored[i].BaseDelayMs
		}
		if lj == 0 {
			lj = scored[j].BaseDelayMs
		}
		return li < lj
	})
	return scored
}

// FindPrimarySelector locates the main manual Selector proxy group.
func FindPrimarySelector(proxies map[string]api.ProxyInfo) string {
	var selectors []string
	for name, p := range proxies {
		if p.Type == "Selector" && name != "GLOBAL" {
			selectors = append(selectors, name)
		}
	}
	sort.Strings(selectors)
	for _, name := range selectors {
		if strings.Contains(name, "节点选择") || strings.EqualFold(name, "PROXY") || strings.EqualFold(name, "Proxy") {
			return name
		}
	}
	if len(selectors) > 0 {
		return selectors[0]
	}
	return ""
}

// UnlockProbeFunc tests live AI reachability through the local proxy port.
type UnlockProbeFunc func(ctx context.Context, mixedPort int) *api.AIUnlockReport

// SelectAndVerifyAINode ranks candidates and verifies the chosen node with a live Location/status check
// (falling back across top 3 candidates if a node redirects to Google /sorry CAPTCHA or returns 403).
func SelectAndVerifyAINode(
	ctx context.Context,
	client *api.Client,
	mixedPort int,
	groupName string,
	sharedGroups []string,
	candidates []string,
) (*NodeAIScore, *api.AIUnlockReport, int, error) {
	return SelectAndVerifyAINodeWithProbe(ctx, client, mixedPort, groupName, sharedGroups, candidates, api.ProbeAIUnlock)
}

// SelectAndVerifyAINodeWithProbe is the testable core of SelectAndVerifyAINode with an injectable probe function.
func SelectAndVerifyAINodeWithProbe(
	ctx context.Context,
	client *api.Client,
	mixedPort int,
	groupName string,
	sharedGroups []string,
	candidates []string,
	probeFn UnlockProbeFunc,
) (*NodeAIScore, *api.AIUnlockReport, int, error) {
	ranked := RankNodesForAI(client, candidates, 8)
	if len(ranked) == 0 {
		return nil, nil, 0, fmt.Errorf("all %d candidate nodes timed out", len(candidates))
	}

	proxies, _ := client.GetProxies()
	applySwitch := func(node string) error {
		if err := client.SelectProxy(groupName, node); err != nil {
			return err
		}
		for _, sg := range sharedGroups {
			if sg == groupName {
				continue
			}
			if sp, ok := proxies[sg]; ok && sliceContains(sp.All, node) {
				_ = client.SelectProxy(sg, node)
			}
		}
		_ = client.CloseAllConnections()
		_ = client.FlushFakeIP()
		return nil
	}

	maxAttempts := 3
	if len(ranked) < maxAttempts {
		maxAttempts = len(ranked)
	}

	var (
		bestCand    *NodeAIScore
		bestUnlock  *api.AIUnlockReport
		bestBlocked = 999
		attempts    int
		currentNode string
	)

	for i := 0; i < maxAttempts; i++ {
		if ctx.Err() != nil {
			break
		}
		cand := ranked[i]
		attempts++
		if err := applySwitch(cand.Node); err != nil {
			continue
		}
		currentNode = cand.Node
		if mixedPort <= 0 || probeFn == nil {
			c := cand
			return &c, nil, attempts, nil
		}

		verifyCtx, cancel := context.WithTimeout(ctx, 7*time.Second)
		unlockRep := probeFn(verifyCtx, mixedPort)
		cancel()

		if unlockRep != nil && unlockRep.AllAvailable() {
			c := cand
			return &c, unlockRep, attempts, nil
		}

		blocked := 3
		if unlockRep != nil {
			blocked = unlockRep.BlockedCount()
		}
		if bestCand == nil || blocked < bestBlocked {
			c := cand
			bestCand = &c
			bestUnlock = unlockRep
			bestBlocked = blocked
		}
	}

	if bestCand == nil {
		c := ranked[0]
		if currentNode != c.Node {
			_ = applySwitch(c.Node)
		}
		return &c, nil, attempts, nil
	}
	if currentNode != bestCand.Node {
		_ = applySwitch(bestCand.Node)
	}
	return bestCand, bestUnlock, attempts, nil
}

// OptimizeOptions configures RunAutoOptimize for CLI, TUI, and Menu Bar callers.
type OptimizeOptions struct {
	Client        *api.Client
	MixedPort     int
	Mode          string
	Proxies       map[string]api.ProxyInfo
	Rules         []api.RuleItem
	Connections   []api.ConnectionItem
	ExitIP        *api.ExitIPInfo
	AIUnlock      *api.AIUnlockReport
	IPRotating    bool
	ForceSwitchAI bool
	VerifyAI      bool
	// AddRules persists custom rules and reloads mihomo; returns the number of newly added rules.
	AddRules    func(rules []string) (int, error)
	ProbeUnlock UnlockProbeFunc
	FetchExitIP func(mixedPort int) (*api.ExitIPInfo, error)
}

// OptimizeResult summarizes one-shot optimization output for `manta optimize --json`, TUI, and Menu Bar.
type OptimizeResult struct {
	Healthy           bool                `json:"healthy"`
	Actions           []string            `json:"actions"`
	StaleConnsCleared int                 `json:"stale_conns_cleared"`
	PinnedGroups      int                 `json:"pinned_groups"`
	AlignedGroups     int                 `json:"aligned_groups"`
	RulesAdded        int                 `json:"rules_added"`
	PrimaryGroup      string              `json:"primary_group,omitempty"`
	SelectedNode      string              `json:"selected_node,omitempty"`
	SelectedScore     *NodeAIScore        `json:"selected_score,omitempty"`
	VerifiedAttempts  int                 `json:"verified_attempts,omitempty"`
	ExitIP            *api.ExitIPInfo     `json:"exit_ip,omitempty"`
	AIUnlock          *api.AIUnlockReport `json:"ai_unlock,omitempty"`
}

// RunAutoOptimize runs the unified remediation pipeline: analyze routing/groups/IP risk,
// pin dynamic groups, align split groups, persist missing rules, switch & live-verify an AI-clean node
// when needed, and flush stale connections + Fake-IP DNS cache.
func RunAutoOptimize(ctx context.Context, opts OptimizeOptions) (*OptimizeResult, error) {
	if opts.Client == nil {
		return nil, fmt.Errorf("api client is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	probeFn := opts.ProbeUnlock
	if probeFn == nil && opts.VerifyAI && opts.MixedPort > 0 {
		probeFn = api.ProbeAIUnlock
	}
	fetchIPFn := opts.FetchExitIP
	if fetchIPFn == nil && opts.MixedPort > 0 {
		fetchIPFn = api.FetchExitIP
	}

	mode := opts.Mode
	if mode == "" {
		liveCfg, err := opts.Client.GetConfigs()
		if err != nil {
			return nil, fmt.Errorf("read controller config: %w", err)
		}
		mode = liveCfg.Mode
	}

	proxies := opts.Proxies
	if len(proxies) == 0 {
		p, err := opts.Client.GetProxies()
		if err != nil {
			return nil, fmt.Errorf("read proxies: %w", err)
		}
		proxies = p
	} else {
		copied := make(map[string]api.ProxyInfo, len(proxies))
		for k, v := range proxies {
			copied[k] = v
		}
		proxies = copied
	}

	rules := opts.Rules
	if rules == nil {
		if r, err := opts.Client.GetRules(); err == nil {
			rules = r
		}
	}

	conns := opts.Connections
	if conns == nil {
		if cs, err := opts.Client.GetConnections(); err == nil && cs != nil {
			conns = cs.Connections
		}
	}

	exitIP := opts.ExitIP
	if exitIP == nil && fetchIPFn != nil && opts.MixedPort > 0 {
		if info, err := fetchIPFn(opts.MixedPort); err == nil {
			exitIP = info
		}
	}

	rep := Analyze(mode, rules, proxies, conns, exitIP)
	plan := BuildOptimizePlan(rep, proxies)

	res := &OptimizeResult{
		Actions: []string{},
		ExitIP:  exitIP,
	}
	changed := false

	// 1. Pin dynamic groups (LoadBalance / URLTest) to their current leaf node.
	if len(plan.PinActions) > 0 {
		for _, act := range plan.PinActions {
			if err := opts.Client.SelectProxy(act.Group, act.Node); err == nil {
				res.PinnedGroups++
				if p, ok := proxies[act.Group]; ok {
					p.Now = act.Node
					proxies[act.Group] = p
				}
			}
		}
		if res.PinnedGroups > 0 {
			changed = true
			res.Actions = append(res.Actions, fmt.Sprintf("pinned %d dynamic group(s)", res.PinnedGroups))
		}
	}

	// 2. Align split-routing Selector groups onto a shared node.
	if len(plan.AlignActions) > 0 {
		for _, act := range plan.AlignActions {
			if err := opts.Client.SelectProxy(act.Group, act.Node); err == nil {
				res.AlignedGroups++
				if p, ok := proxies[act.Group]; ok {
					p.Now = act.Node
					proxies[act.Group] = p
				}
			}
		}
		if res.AlignedGroups > 0 {
			changed = true
			res.Actions = append(res.Actions, fmt.Sprintf("aligned %d split group(s)", res.AlignedGroups))
		}
	}

	// 3. Persist suggested custom rules when groups cannot be aligned directly.
	if len(plan.RuleActions) > 0 && opts.AddRules != nil {
		if added, err := opts.AddRules(plan.RuleActions); err == nil && added > 0 {
			res.RulesAdded = added
			changed = true
			res.Actions = append(res.Actions, fmt.Sprintf("added %d custom rule(s)", added))
		}
	}

	// 4. Probe current AI unlock status if requested and not already supplied.
	aiUnlock := opts.AIUnlock
	if aiUnlock == nil && opts.VerifyAI && probeFn != nil && opts.MixedPort > 0 && !opts.ForceSwitchAI && !opts.IPRotating && !plan.NeedCleanerNode {
		if changed || plan.CloseConnections {
			_ = opts.Client.CloseAllConnections()
			_ = opts.Client.FlushFakeIP()
		}
		probeCtx, cancel := context.WithTimeout(ctx, 7*time.Second)
		aiUnlock = probeFn(probeCtx, opts.MixedPort)
		cancel()
	}
	res.AIUnlock = aiUnlock

	// 5. Switch & live-verify a clean AI node if needed.
	needSwitch := opts.ForceSwitchAI || opts.IPRotating || plan.NeedCleanerNode || (aiUnlock != nil && aiUnlock.BlockedCount() > 0)
	switchedNode := false
	if needSwitch {
		primary := FindPrimarySelector(proxies)
		if primary != "" {
			res.PrimaryGroup = primary
			sharedSet := make(map[string]bool)
			var shared []string
			if rep != nil {
				for _, s := range rep.SplitIssues {
					for _, r := range s.Routes {
						if p, ok := proxies[r.TopGroup]; ok && p.Type == "Selector" && !sharedSet[r.TopGroup] {
							sharedSet[r.TopGroup] = true
							shared = append(shared, r.TopGroup)
						}
					}
				}
			}
			cands := CandidateCleanNodes(primary, proxies, shared)
			if len(cands) == 0 {
				if pg, ok := proxies[primary]; ok {
					for _, n := range pg.All {
						if isBuiltinTarget(n) || isInfoNode(n) {
							continue
						}
						if p, exists := proxies[n]; exists && (p.Type == "Selector" || isDynamicGroupType(p.Type)) {
							continue
						}
						cands = append(cands, n)
					}
				}
			}

			verifyPort := 0
			var verifyProbe UnlockProbeFunc
			if opts.VerifyAI && opts.MixedPort > 0 && probeFn != nil {
				verifyPort = opts.MixedPort
				verifyProbe = probeFn
			}
			if len(cands) > 0 {
				chosen, verifiedUnlock, attempts, err := SelectAndVerifyAINodeWithProbe(
					ctx,
					opts.Client,
					verifyPort,
					primary,
					shared,
					cands,
					verifyProbe,
				)
				if err == nil && chosen != nil {
					switchedNode = true
					changed = true
					res.SelectedNode = chosen.Node
					res.SelectedScore = chosen
					res.VerifiedAttempts = attempts
					if verifiedUnlock != nil {
						res.AIUnlock = verifiedUnlock
					}
					ms := chosen.AvgAIMs
					if ms == 0 {
						ms = chosen.BaseDelayMs
					}
					if chosen.Score > 0 {
						res.Actions = append(res.Actions, fmt.Sprintf("switched %s → %s (%d/3 AI, %dms)", primary, chosen.Node, chosen.Score, ms))
					} else {
						res.Actions = append(res.Actions, fmt.Sprintf("switched %s → %s (%dms)", primary, chosen.Node, ms))
					}
				}
			}
		}
	}

	// 6. Flush stale connections and Fake-IP cache when anything changed or stale connections existed.
	if plan.CloseConnections || changed {
		if !switchedNode {
			_ = opts.Client.CloseAllConnections()
			_ = opts.Client.FlushFakeIP()
		}
		if rep != nil && rep.StaleConns > 0 {
			res.StaleConnsCleared = rep.StaleConns
			res.Actions = append([]string{fmt.Sprintf("cleared %d stale conn(s)", rep.StaleConns)}, res.Actions...)
		}
	}

	// 7. Refresh exit IP after switching nodes.
	if switchedNode && fetchIPFn != nil && opts.MixedPort > 0 {
		if info, err := fetchIPFn(opts.MixedPort); err == nil {
			res.ExitIP = info
		}
	}

	res.Healthy = res.AIUnlock == nil || res.AIUnlock.AllAvailable()
	return res, nil
}
