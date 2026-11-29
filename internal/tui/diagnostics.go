package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	zone "github.com/lrstanley/bubblezone"

	"github.com/0xfelixli/manta/internal/api"
	"github.com/0xfelixli/manta/internal/config"
	"github.com/0xfelixli/manta/internal/diag"
)

type diagActionKind int

const (
	diagActAlign diagActionKind = iota
	diagActPin
)

type diagCursorTarget struct {
	kind       diagActionKind
	splitIdx   int
	dynamicIdx int
}

func (m model) diagTargets() []diagCursorTarget {
	if m.diagReport == nil {
		return nil
	}
	var out []diagCursorTarget
	for i := range m.diagReport.SplitIssues {
		out = append(out, diagCursorTarget{kind: diagActAlign, splitIdx: i})
	}
	for i := range m.diagReport.DynamicIssues {
		out = append(out, diagCursorTarget{kind: diagActPin, dynamicIdx: i})
	}
	return out
}

func (m *model) clampDiagCursor() {
	targets := m.diagTargets()
	if len(targets) == 0 {
		m.diagCursor = 0
		return
	}
	if m.diagCursor < 0 {
		m.diagCursor = 0
	}
	if m.diagCursor >= len(targets) {
		m.diagCursor = len(targets) - 1
	}
}

func (m model) handleDiagnosticsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	targets := m.diagTargets()
	switch msg.String() {
	case "up", "k":
		if m.diagCursor > 0 {
			m.diagCursor--
		}
		return m, nil, true
	case "down", "j":
		if m.diagCursor < len(targets)-1 {
			m.diagCursor++
		}
		return m, nil, true
	case "o":
		if !m.online {
			return m, m.setToast(toastWarn, "⚠ Proxy daemon is offline; press 'p' to start"), true
		}
		m.busy = true
		return m, tea.Batch(m.setToast(toastBusy, "⚡ Auto optimizing routing, groups & AI exit node..."), m.autoOptimizeCmd()), true
	case "a":
		if !m.online {
			return m, m.setToast(toastWarn, "⚠ Proxy daemon is offline; press 'p' to start"), true
		}
		if m.probingAI {
			return m, nil, true
		}
		m.probingAI = true
		return m, tea.Batch(m.setToast(toastBusy, "Checking Gemini, Claude & OpenAI unlock..."), m.probeAIUnlockCmd()), true
	case "t":
		if m.probingIP {
			return m, nil, true
		}
		m.probingIP = true
		return m, tea.Batch(m.setToast(toastBusy, "Probing exit IP across 4 fresh connections..."), m.probeIPStabilityCmd()), true
	case "f", "enter":
		if len(targets) == 0 || m.diagCursor < 0 || m.diagCursor >= len(targets) {
			return m, m.setToast(toastInfo, "No actionable routing/group issue selected"), true
		}
		tgt := targets[m.diagCursor]
		if tgt.kind == diagActAlign {
			iss := m.diagReport.SplitIssues[tgt.splitIdx]
			if iss.AlignTargetNode != "" && len(iss.AlignGroups) > 0 {
				m.busy = true
				return m, tea.Batch(
					m.setToast(toastBusy, fmt.Sprintf("Aligning %s groups → %s...", iss.Family, iss.AlignTargetNode)),
					m.alignGroupsCmd(iss.AlignGroups, iss.AlignTargetNode),
				), true
			}
			if len(iss.SuggestedRules) > 0 {
				m.busy = true
				return m, tea.Batch(
					m.setToast(toastBusy, fmt.Sprintf("Adding persistent rule for %s...", iss.Family)),
					m.addCustomRulesCmd(iss.SuggestedRules),
				), true
			}
			return m, m.setToast(toastWarn, "⚠ Groups do not share a common node; pin a rule or switch manually"), true
		}
		iss := m.diagReport.DynamicIssues[tgt.dynamicIdx]
		if iss.CanPin {
			m.busy = true
			return m, tea.Batch(
				m.setToast(toastBusy, fmt.Sprintf("Pinning %s → %s...", iss.TopGroup, iss.LeafNode)),
				m.pinDynamicGroupCmd(iss.TopGroup, iss.LeafNode),
			), true
		}
		return m, m.setToast(toastInfo, fmt.Sprintf("%s cannot be pinned automatically (select a node in 2 Proxies)", iss.TopGroup)), true
	case "R":
		if len(targets) == 0 || m.diagCursor < 0 || m.diagCursor >= len(targets) {
			return m, nil, true
		}
		tgt := targets[m.diagCursor]
		if tgt.kind == diagActAlign {
			iss := m.diagReport.SplitIssues[tgt.splitIdx]
			if len(iss.SuggestedRules) > 0 {
				m.busy = true
				return m, tea.Batch(
					m.setToast(toastBusy, fmt.Sprintf("Adding custom rule for %s...", iss.Family)),
					m.addCustomRulesCmd(iss.SuggestedRules),
				), true
			}
		}
		return m, nil, true
	}
	return m, nil, false
}

func (m model) handleDiagnosticsMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Button != tea.MouseButtonLeft || msg.Action != tea.MouseActionPress {
		return m, nil
	}
	switch {
	case zone.Get("diag:optimize").InBounds(msg):
		if !m.online {
			return m, m.setToast(toastWarn, "⚠ Proxy daemon is offline; press 'p' to start")
		}
		m.busy = true
		return m, tea.Batch(m.setToast(toastBusy, "⚡ Auto optimizing routing, groups & AI exit node..."), m.autoOptimizeCmd())
	case zone.Get("diag:ai").InBounds(msg), zone.Get("diag:ai2").InBounds(msg):
		if !m.online {
			return m, m.setToast(toastWarn, "⚠ Proxy daemon is offline; press 'p' to start")
		}
		if m.probingAI {
			return m, nil
		}
		m.probingAI = true
		return m, tea.Batch(m.setToast(toastBusy, "Checking Gemini, Claude & OpenAI unlock..."), m.probeAIUnlockCmd())
	case zone.Get("diag:rescan").InBounds(msg):
		m.busy = true
		return m, tea.Batch(m.setToast(toastBusy, "Re-scanning routing & proxy groups..."), m.loadStateCmd())
	case zone.Get("diag:probe").InBounds(msg), zone.Get("diag:probe2").InBounds(msg):
		if m.probingIP {
			return m, nil
		}
		m.probingIP = true
		return m, tea.Batch(m.setToast(toastBusy, "Probing exit IP across 4 fresh connections..."), m.probeIPStabilityCmd())
	case zone.Get("diag:closeconns").InBounds(msg), zone.Get("diag:closeconns2").InBounds(msg):
		m.busy = true
		return m, tea.Batch(m.setToast(toastBusy, "Closing active connections & flushing DNS..."), m.closeAllConnsCmd())
	}

	if m.diagReport != nil {
		for i, iss := range m.diagReport.SplitIssues {
			if zone.Get(fmt.Sprintf("diag:align:%d", i)).InBounds(msg) && iss.AlignTargetNode != "" && len(iss.AlignGroups) > 0 {
				m.busy = true
				return m, tea.Batch(
					m.setToast(toastBusy, fmt.Sprintf("Aligning %s groups → %s...", iss.Family, iss.AlignTargetNode)),
					m.alignGroupsCmd(iss.AlignGroups, iss.AlignTargetNode),
				)
			}
			if zone.Get(fmt.Sprintf("diag:rule:%d", i)).InBounds(msg) && len(iss.SuggestedRules) > 0 {
				m.busy = true
				return m, tea.Batch(
					m.setToast(toastBusy, fmt.Sprintf("Adding persistent rule for %s...", iss.Family)),
					m.addCustomRulesCmd(iss.SuggestedRules),
				)
			}
		}
		for i, iss := range m.diagReport.DynamicIssues {
			if zone.Get(fmt.Sprintf("diag:pin:%d", i)).InBounds(msg) && iss.CanPin {
				m.busy = true
				return m, tea.Batch(
					m.setToast(toastBusy, fmt.Sprintf("Pinning %s → %s...", iss.TopGroup, iss.LeafNode)),
					m.pinDynamicGroupCmd(iss.TopGroup, iss.LeafNode),
				)
			}
		}
	}
	return m, nil
}

func (m model) probeIPStabilityCmd() tea.Cmd {
	port := m.cfg.MixedPort
	parentCtx := m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parentCtx, 25*time.Second)
		defer cancel()
		rep, err := api.ProbeExitIPStability(ctx, port, 4)
		return ipStabilityMsg{report: rep, err: err}
	}
}

func (m model) probeAIUnlockCmd() tea.Cmd {
	port := m.cfg.MixedPort
	parentCtx := m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parentCtx, 12*time.Second)
		defer cancel()
		rep := api.ProbeAIUnlock(ctx, port)
		return aiUnlockMsg{report: rep}
	}
}

func (m model) alignGroupsCmd(groups []string, targetNode string) tea.Cmd {
	client := m.client
	return func() tea.Msg {
		for _, g := range groups {
			if err := client.SelectProxy(g, targetNode); err != nil {
				return actionResultMsg{err: fmt.Errorf("switch %s → %s: %w", g, targetNode, err)}
			}
		}
		_ = client.CloseAllConnections()
		_ = client.FlushFakeIP()
		return actionResultMsg{
			status:    fmt.Sprintf("✓ Aligned %d groups → %s (connections reset)", len(groups), targetNode),
			kind:      toastSuccess,
			reload:    true,
			refreshIP: true,
		}
	}
}

func (m model) pinDynamicGroupCmd(topGroup, leafNode string) tea.Cmd {
	client := m.client
	return func() tea.Msg {
		if err := client.SelectProxy(topGroup, leafNode); err != nil {
			return actionResultMsg{err: err}
		}
		_ = client.CloseAllConnections()
		_ = client.FlushFakeIP()
		return actionResultMsg{
			status:    fmt.Sprintf("✓ Pinned %s → %s (bypassed dynamic group)", topGroup, leafNode),
			kind:      toastSuccess,
			reload:    true,
			refreshIP: true,
		}
	}
}

func (m model) addCustomRulesCmd(newRules []string) tea.Cmd {
	mgr := m.mgr
	client := m.client
	online := m.online
	cfgSnap := cloneAppConfig(m.cfg, m.tunOn)
	return func() tea.Msg {
		if mgr == nil {
			return actionResultMsg{err: fmt.Errorf("config manager unavailable")}
		}
		existing := make(map[string]bool, len(cfgSnap.CustomRules))
		for _, r := range cfgSnap.CustomRules {
			existing[r] = true
		}
		added := 0
		prepended := make([]string, 0, len(newRules)+len(cfgSnap.CustomRules))
		for _, r := range newRules {
			if !existing[r] {
				prepended = append(prepended, r)
				existing[r] = true
				added++
			}
		}
		if added == 0 {
			return actionResultMsg{status: "Custom rules already present", kind: toastInfo}
		}
		cfgSnap.CustomRules = append(prepended, cfgSnap.CustomRules...)
		if err := config.Save(mgr.Paths, cfgSnap); err != nil {
			return actionResultMsg{err: err}
		}
		reloaded := false
		if online {
			if err := config.BuildRuntimeConfig(mgr.Paths, cfgSnap); err != nil {
				return actionResultMsg{err: err}
			}
			if err := client.ReloadConfig(mgr.Paths.RuntimeFile); err != nil {
				return actionResultMsg{err: fmt.Errorf("saved rule, reload failed: %w", err)}
			}
			_ = client.CloseAllConnections()
			_ = client.FlushFakeIP()
			reloaded = true
		}
		return actionResultMsg{
			status:         fmt.Sprintf("✓ Added %d custom rule(s) & hot-reloaded", added),
			kind:           toastSuccess,
			reload:         reloaded,
			refreshIP:      reloaded,
			setCustomRules: cfgSnap.CustomRules,
		}
	}
}

func (m model) autoOptimizeCmd() tea.Cmd {
	client := m.client
	mgr := m.mgr
	online := m.online
	rep := m.diagReport
	ipProbe := m.ipProbe
	aiUnlock := m.aiUnlock
	proxies := make(map[string]api.ProxyInfo, len(m.proxies))
	for k, v := range m.proxies {
		proxies[k] = v
	}
	cfgSnap := cloneAppConfig(m.cfg, m.tunOn)

	return func() tea.Msg {
		if !online {
			return actionResultMsg{err: fmt.Errorf("proxy daemon is offline; press 'p' to start")}
		}

		plan := diag.BuildOptimizePlan(rep, proxies)
		var steps []string
		changed := false
		switchedNode := false
		var updatedRules []string

		if len(plan.PinActions) > 0 {
			pinned := 0
			for _, act := range plan.PinActions {
				if err := client.SelectProxy(act.Group, act.Node); err == nil {
					pinned++
					if p, ok := proxies[act.Group]; ok {
						p.Now = act.Node
						proxies[act.Group] = p
					}
				}
			}
			if pinned > 0 {
				changed = true
				steps = append(steps, fmt.Sprintf("pinned %d dynamic group(s)", pinned))
			}
		}

		if len(plan.AlignActions) > 0 {
			aligned := 0
			for _, act := range plan.AlignActions {
				if err := client.SelectProxy(act.Group, act.Node); err == nil {
					aligned++
					if p, ok := proxies[act.Group]; ok {
						p.Now = act.Node
						proxies[act.Group] = p
					}
				}
			}
			if aligned > 0 {
				changed = true
				steps = append(steps, fmt.Sprintf("aligned %d split group(s)", aligned))
			}
		}

		if len(plan.RuleActions) > 0 && mgr != nil {
			existing := make(map[string]bool, len(cfgSnap.CustomRules))
			for _, r := range cfgSnap.CustomRules {
				existing[r] = true
			}
			var prepended []string
			for _, r := range plan.RuleActions {
				if !existing[r] {
					prepended = append(prepended, r)
					existing[r] = true
				}
			}
			if len(prepended) > 0 {
				cfgSnap.CustomRules = append(prepended, cfgSnap.CustomRules...)
				if err := config.Save(mgr.Paths, cfgSnap); err == nil {
					if err := config.BuildRuntimeConfig(mgr.Paths, cfgSnap); err == nil {
						if err := client.ReloadConfig(mgr.Paths.RuntimeFile); err == nil {
							updatedRules = cfgSnap.CustomRules
							changed = true
							steps = append(steps, fmt.Sprintf("added %d rule(s)", len(prepended)))
						}
					}
				}
			}
		}

		if (ipProbe != nil && ipProbe.Rotating) || plan.NeedCleanerNode || aiUnlock.BlockedCount() > 0 {
			primary := findPrimarySelector(proxies)
			if primary != "" {
				var shared []string
				if rep != nil {
					for _, s := range rep.SplitIssues {
						for _, r := range s.Routes {
							if p, ok := proxies[r.TopGroup]; ok && p.Type == "Selector" {
								shared = append(shared, r.TopGroup)
							}
						}
					}
				}
				cands := diag.CandidateCleanNodes(primary, proxies, shared)
				ranked := diag.RankNodesForAI(client, cands, 8)
				if len(ranked) > 0 {
					top := ranked[0]
					if err := client.SelectProxy(primary, top.Node); err == nil {
						for _, sg := range shared {
							if sg == primary {
								continue
							}
							if sp, ok := proxies[sg]; ok && sliceContainsStr(sp.All, top.Node) {
								_ = client.SelectProxy(sg, top.Node)
							}
						}
						switchedNode = true
						changed = true
						ms := top.AvgAIMs
						if ms == 0 {
							ms = top.BaseDelayMs
						}
						if top.Score > 0 {
							steps = append(steps, fmt.Sprintf("switched to %s (%d/3 AI, %dms)", cleanDisplay(top.Node), top.Score, ms))
						} else {
							steps = append(steps, fmt.Sprintf("switched to %s (%dms)", cleanDisplay(top.Node), ms))
						}
					}
				}
			}
		}

		if plan.CloseConnections || changed {
			_ = client.CloseAllConnections()
			_ = client.FlushFakeIP()
			if rep != nil && rep.StaleConns > 0 {
				steps = append([]string{fmt.Sprintf("cleared %d stale conn(s)", rep.StaleConns)}, steps...)
			}
		}

		if len(steps) == 0 {
			return actionResultMsg{
				status: "✓ Already optimal — no routing or group issues found",
				kind:   toastSuccess,
				reload: true,
			}
		}
		return actionResultMsg{
			status:         "⚡ Optimized: " + strings.Join(steps, " • "),
			kind:           toastSuccess,
			reload:         true,
			refreshIP:      switchedNode || changed,
			setCustomRules: updatedRules,
		}
	}
}

func findPrimarySelector(proxies map[string]api.ProxyInfo) string {
	for name, p := range proxies {
		if p.Type == "Selector" && name != "GLOBAL" &&
			(strings.Contains(name, "节点选择") || strings.EqualFold(name, "PROXY") || strings.EqualFold(name, "Proxy")) {
			return name
		}
	}
	for name, p := range proxies {
		if p.Type == "Selector" && name != "GLOBAL" {
			return name
		}
	}
	return ""
}

func sliceContainsStr(items []string, target string) bool {
	for _, it := range items {
		if it == target {
			return true
		}
	}
	return false
}

func (m model) renderDiagnostics(w, bodyH int) string {
	probeBtnLabel := "Test IP 4x"
	if m.probingIP {
		probeBtnLabel = m.spin.View() + " Probing..."
	}
	aiBtnLabel := "Check AI"
	if m.probingAI {
		aiBtnLabel = m.spin.View() + " AI..."
	}
	leftActions := strings.Join([]string{
		zone.Mark("diag:optimize", btnAccentStyle.Render("⚡ Auto Optimize")),
		zone.Mark("diag:ai", btnStyle.Render(aiBtnLabel)),
		zone.Mark("diag:probe", btnStyle.Render(probeBtnLabel)),
		zone.Mark("diag:rescan", btnStyle.Render("Re-Scan")),
		zone.Mark("diag:closeconns", btnStyle.Render("Close Conns")),
	}, "  ")

	issueCount := m.diagIssueCount()
	summaryBadge := pillOnlineStyle.Render("● ALL CLEAR")
	if !m.online {
		summaryBadge = pillOfflineStyle.Render("● OFFLINE")
	} else if issueCount > 0 {
		summaryBadge = toastWarnStyle.Render(fmt.Sprintf("⚠ %d ISSUE(S)", issueCount))
	}
	actionRow := joinLeftRight(leftActions, summaryBadge, w)

	// Two columns: Left 58% (Split Routing top + Dynamic Groups bottom), Right 42% (Exit IP Stability & Risk)
	usable := w - 5
	leftW := usable * 58 / 100
	if leftW < 34 {
		leftW = 34
	}
	rightW := usable - leftW
	if rightW < 26 {
		rightW = 26
	}

	availH := bodyH - 2
	if availH < 10 {
		availH = 10
	}
	topCardInnerH := (availH - 4) / 2
	if topCardInnerH < 4 {
		topCardInnerH = 4
	}
	botCardInnerH := availH - 4 - topCardInnerH
	if botCardInnerH < 4 {
		botCardInnerH = 4
	}
	rightInnerH := availH - 2
	if rightInnerH < 8 {
		rightInnerH = 8
	}

	targets := m.diagTargets()
	selectedTarget := diagCursorTarget{splitIdx: -1, dynamicIdx: -1}
	if len(targets) > 0 && m.diagCursor >= 0 && m.diagCursor < len(targets) {
		selectedTarget = targets[m.diagCursor]
	}

	// Card 1: Split Routing
	lw := leftW - 2
	splitSub := "Google / OpenAI / Claude"
	if lw < 48 {
		splitSub = "AI / Google"
	}
	splitLines := []string{
		joinLeftRight(cardTitleStyle.Render("1. Split-Exit Routing"), dimStyle.Render(splitSub), lw),
		dimStyle.Render(strings.Repeat("─", lw)),
	}
	if !m.online {
		splitLines = append(splitLines, dimStyle.Render("Start proxy daemon ('p') to inspect active routing rules."))
	} else if m.diagReport == nil || (len(m.diagReport.SplitIssues) == 0 && m.diagReport.StaleConns == 0) {
		if strings.EqualFold(m.mode, "global") || strings.EqualFold(m.mode, "direct") {
			splitLines = append(splitLines, activeMarkStyle.Render(fmt.Sprintf("✓ Mode is %s — all domains share one outbound", strings.ToUpper(m.mode))))
		} else {
			splitLines = append(splitLines, activeMarkStyle.Render("✓ No split-exit routing detected across AI/Google domains"))
		}
	} else {
		if m.diagReport.StaleConns > 0 {
			staleLabel := fmt.Sprintf("⚠ %d stale conn(s) from old profile", m.diagReport.StaleConns)
			if lw < 48 {
				staleLabel = fmt.Sprintf("⚠ %d stale conn(s)", m.diagReport.StaleConns)
			}
			staleHdr := delayMedStyle.Bold(true).Render(staleLabel)
			splitLines = append(splitLines, joinLeftRight(staleHdr, zone.Mark("diag:closeconns2", miniBtnStyle.Render("Clear Stale")), lw))
			for idx, sample := range m.diagReport.StaleConnSamples {
				if idx >= 2 {
					break
				}
				splitLines = append(splitLines, ansi.Truncate("  "+dimStyle.Render(sample), lw, "…"))
			}
		}
		for i, iss := range m.diagReport.SplitIssues {
			isSel := selectedTarget.kind == diagActAlign && selectedTarget.splitIdx == i
			prefix := "  "
			if isSel {
				prefix = exitLabelStyle.Render("▸ ")
			}
			hdrLeft := prefix + delayBadStyle.Bold(true).Render("⚠ "+iss.Family)
			alignLbl := "Align Groups"
			ruleLbl := "Pin Rule"
			if lw < 46 {
				alignLbl = "Align"
				ruleLbl = "Rule"
			}
			var btns []string
			if iss.AlignTargetNode != "" && len(iss.AlignGroups) > 0 {
				btns = append(btns, zone.Mark(fmt.Sprintf("diag:align:%d", i), miniBtnStyle.Render(alignLbl)))
			}
			if len(iss.SuggestedRules) > 0 {
				btns = append(btns, zone.Mark(fmt.Sprintf("diag:rule:%d", i), miniBtnStyle.Render(ruleLbl)))
			}
			splitLines = append(splitLines, joinLeftRight(hdrLeft, strings.Join(btns, " "), lw))
			for _, r := range iss.Routes {
				domMax := 20
				grpMax := 14
				leafMax := lw - domMax - grpMax - 12
				if leafMax < 10 {
					leafMax = 10
				}
				srcTag := ""
				if r.Source == "live" {
					srcTag = " [live]"
				}
				line := fmt.Sprintf("  %s -> %s -> %s%s",
					rowTextStyle.Render(ansi.Truncate(r.Domain, domMax, "…")),
					dimStyle.Render(ansi.Truncate(cleanDisplay(r.TopGroup), grpMax, "…")),
					exitLabelStyle.Render(ansi.Truncate(cleanDisplay(r.LeafNode), leafMax, "…")),
					dimStyle.Render(srcTag),
				)
				splitLines = append(splitLines, ansi.Truncate(line, lw, "…"))
			}
		}
	}
	if len(splitLines) > topCardInnerH {
		splitLines = splitLines[:topCardInnerH]
	}
	cardSplit := cardStyle.Width(leftW).Height(topCardInnerH).MaxHeight(topCardInnerH + 2).Render(strings.Join(splitLines, "\n"))

	// Card 2: Dynamic / Auto Proxy Groups
	dynTitle := "2. Dynamic / Auto Proxy Groups"
	dynSub := "LoadBalance / URLTest"
	if lw < 54 {
		dynTitle = "2. Dynamic Groups"
		dynSub = "LB / URLTest"
	}
	dynLines := []string{
		joinLeftRight(cardTitleStyle.Render(dynTitle), dimStyle.Render(dynSub), lw),
		dimStyle.Render(strings.Repeat("─", lw)),
	}
	if !m.online {
		dynLines = append(dynLines, dimStyle.Render("Start proxy daemon ('p') to inspect proxy group chains."))
	} else if m.diagReport == nil || len(m.diagReport.DynamicIssues) == 0 {
		dynLines = append(dynLines, activeMarkStyle.Render("✓ All proxy groups resolve to fixed Selector nodes"))
	} else {
		for i, iss := range m.diagReport.DynamicIssues {
			isSel := selectedTarget.kind == diagActPin && selectedTarget.dynamicIdx == i
			prefix := "  "
			if isSel {
				prefix = exitLabelStyle.Render("▸ ")
			}
			sevBadge := delayMedStyle.Render("WARN")
			if iss.Severity == diag.SeverityHigh {
				sevBadge = delayBadStyle.Render("HIGH")
			} else if iss.Severity == diag.SeverityInfo {
				sevBadge = dimStyle.Render("INFO")
			}
			leftTxt := fmt.Sprintf("%s%s %s (%s)", prefix, sevBadge, cleanDisplay(iss.TopGroup), iss.DynamicType)
			rightBtn := ""
			if iss.CanPin {
				rightBtn = zone.Mark(fmt.Sprintf("diag:pin:%d", i), miniBtnStyle.Render("Pin Leaf"))
			}
			dynLines = append(dynLines, joinLeftRight(leftTxt, rightBtn, lw))

			chainParts := make([]string, 0, len(iss.Chain))
			for _, hop := range iss.Chain {
				chainParts = append(chainParts, cleanDisplay(hop))
			}
			chainLine := "  " + dimStyle.Render(strings.Join(chainParts, " -> "))
			dynLines = append(dynLines, ansi.Truncate(chainLine, lw, "…"))
		}
	}
	if len(dynLines) > botCardInnerH {
		dynLines = dynLines[:botCardInnerH]
	}
	cardDyn := cardStyle.Width(leftW).Height(botCardInnerH).MaxHeight(botCardInnerH + 2).Render(strings.Join(dynLines, "\n"))

	leftCol := lipgloss.JoinVertical(lipgloss.Left, cardSplit, cardDyn)

	// Card 3: Exit IP Stability, ISP Risk & AI Unlock
	rw := rightW - 2
	probeTitle := "3. Exit IP & AI Unlock"
	probeSub := "Stability & Services"
	if rw < 42 {
		probeTitle = "3. Exit & AI Unlock"
		probeSub = ""
	}
	probeLines := []string{
		joinLeftRight(cardTitleStyle.Render(probeTitle), dimStyle.Render(probeSub), rw),
		dimStyle.Render(strings.Repeat("─", rw)),
	}

	if m.exitIP != nil {
		probeLines = append(probeLines,
			kvLine("Current IP", kvValStyle.Render(m.exitIP.IP), rw),
			kvLine("Location", cleanDisplay(strings.Trim(m.exitIP.Country+", "+m.exitIP.City, ", ")), rw),
			kvLine("ISP", m.exitIP.ISP, rw),
		)
		if m.diagReport != nil && m.diagReport.IPRisk != nil {
			riskVal := activeMarkStyle.Render("✓ Non-cloud ISP")
			if m.diagReport.IPRisk.Datacenter {
				riskVal = delayMedStyle.Render("⚠ Datacenter (" + m.diagReport.IPRisk.Provider + ")")
			}
			probeLines = append(probeLines, kvLine("IP Risk", riskVal, rw))
		}
	} else {
		probeLines = append(probeLines, kvLine("Current IP", dimStyle.Render("(press 'i' to check)"), rw))
	}

	probeLines = append(probeLines, dimStyle.Render(strings.Repeat("─", rw)))
	if m.probingIP {
		probeLines = append(probeLines,
			toastBusyStyle.Render(m.spin.View()+" Probing 4 non-keepalive connections..."),
			dimStyle.Render("Testing whether upstream rotates exit IPs."),
		)
	} else if m.ipProbe != nil {
		probeLines = append(probeLines, kvLine("Samples", fmt.Sprintf("%d/%d ok (%s)", m.ipProbe.Succeeded, m.ipProbe.Samples, m.ipProbe.Endpoint), rw))
		if m.ipProbe.Rotating {
			rotTitle := "⚠ Upstream IP rotation detected!"
			if rw < 36 {
				rotTitle = "⚠ IP rotation detected!"
			}
			obsLine := kvLine("Observed", strings.Join(m.ipProbe.UniqueIPs, " ≠ "), rw)
			if rw < 38 {
				obsLine = ansi.Truncate(strings.Join(m.ipProbe.UniqueIPs, " ≠ "), rw, "…")
			}
			probeLines = append(probeLines,
				delayBadStyle.Bold(true).Render(rotTitle),
				obsLine,
			)
		} else {
			ip := "-"
			if len(m.ipProbe.UniqueIPs) > 0 {
				ip = m.ipProbe.UniqueIPs[0]
			}
			probeLines = append(probeLines,
				activeMarkStyle.Bold(true).Render("✓ Stable single upstream exit ("+ip+")"),
			)
		}
	} else {
		probeLines = append(probeLines,
			dimStyle.Render("4x non-keepalive probe checks upstream IP rotation."),
			zone.Mark("diag:probe2", miniBtnStyle.Render("Run 4x IP Probe (t)")),
		)
	}

	probeLines = append(probeLines, dimStyle.Render(strings.Repeat("─", rw)))
	if m.probingAI {
		probeLines = append(probeLines, toastBusyStyle.Render(m.spin.View()+" Checking Gemini, Claude & OpenAI..."))
	} else if m.aiUnlock != nil {
		probeLines = append(probeLines, joinLeftRight(cardTitleStyle.Render("AI Services Unlock"), dimStyle.Render(m.aiUnlock.CheckedAt.Format("15:04:05")), rw))
		for _, res := range m.aiUnlock.Results {
			var badge string
			switch res.Status {
			case "ok":
				badge = activeMarkStyle.Render(fmt.Sprintf("✓ %s (%dms)", res.Detail, res.LatencyMs))
			case "captcha":
				badge = delayMedStyle.Render("⚠ " + res.Detail)
			default:
				badge = delayBadStyle.Render("✗ " + res.Detail)
			}
			probeLines = append(probeLines, kvLine(res.Service, badge, rw))
		}
	} else {
		probeLines = append(probeLines,
			joinLeftRight(cardTitleStyle.Render("AI Services Unlock"), zone.Mark("diag:ai2", miniBtnStyle.Render("Check AI (a)")), rw),
			dimStyle.Render("Tests Gemini (/sorry), Claude & OpenAI reachability."),
		)
	}

	if len(probeLines) > rightInnerH {
		probeLines = probeLines[:rightInnerH]
	}
	cardProbe := cardStyle.Width(rightW).Height(rightInnerH).MaxHeight(rightInnerH + 2).Render(strings.Join(probeLines, "\n"))

	mainArea := lipgloss.JoinHorizontal(lipgloss.Top, leftCol, " ", cardProbe)
	return lipgloss.JoinVertical(lipgloss.Left, actionRow, "", mainArea)
}
