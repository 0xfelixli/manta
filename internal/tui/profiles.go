package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	zone "github.com/lrstanley/bubblezone"

	"github.com/0xfelixli/manta/internal/config"
)

func newProfileInputs() (nameIn, urlIn textinput.Model) {
	nameIn = textinput.New()
	nameIn.Placeholder = "e.g. main or backup"
	nameIn.CharLimit = 64
	nameIn.Width = 36

	urlIn = textinput.New()
	urlIn.Placeholder = "https://example.com/api/v1/client/subscribe?token=..."
	urlIn.CharLimit = 1024
	urlIn.Width = 44
	return nameIn, urlIn
}

func (m *model) syncProfileNames() {
	if m.cfg == nil || len(m.cfg.Profiles) == 0 {
		m.profileNames = nil
		m.profileCursor = 0
		return
	}
	names := make([]string, 0, len(m.cfg.Profiles))
	for name := range m.cfg.Profiles {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if names[i] == m.cfg.ActiveProfile {
			return true
		}
		if names[j] == m.cfg.ActiveProfile {
			return false
		}
		return names[i] < names[j]
	})
	m.profileNames = names
	if m.profileCursor < 0 {
		m.profileCursor = 0
	}
	if m.profileCursor >= len(names) {
		m.profileCursor = len(names) - 1
	}
}

func (m model) selectedProfileName() string {
	if len(m.profileNames) == 0 || m.profileCursor < 0 || m.profileCursor >= len(m.profileNames) {
		return ""
	}
	return m.profileNames[m.profileCursor]
}

func (m *model) openAddProfileModal() tea.Cmd {
	m.profileAddOpen = true
	m.profileConfirmDel = ""
	m.profileFormFocus = 0
	m.profileUseProxy = false
	m.profileAutoUse = true
	m.profileNameInput.SetValue("")
	m.profileURLInput.SetValue("")
	m.profileURLInput.Blur()
	return m.profileNameInput.Focus()
}

func (m *model) setProfileFormFocus(idx int) tea.Cmd {
	if idx < 0 {
		idx = 3
	}
	if idx > 3 {
		idx = 0
	}
	m.profileFormFocus = idx
	m.profileNameInput.Blur()
	m.profileURLInput.Blur()
	switch idx {
	case 0:
		return m.profileNameInput.Focus()
	case 1:
		return m.profileURLInput.Focus()
	default:
		return nil
	}
}

func (m model) submitProfileForm() (tea.Model, tea.Cmd) {
	name := strings.TrimSpace(m.profileNameInput.Value())
	rawURL := strings.TrimSpace(m.profileURLInput.Value())
	if err := config.ValidateProfileName(name); err != nil {
		return m, m.setToast(toastWarn, "⚠ "+err.Error())
	}
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return m, m.setToast(toastWarn, "⚠ Subscription URL must start with http:// or https://")
	}
	m.profileAddOpen = false
	m.profileNameInput.Blur()
	m.profileURLInput.Blur()
	m.busy = true
	via := ""
	if m.profileUseProxy {
		via = " via local proxy"
	}
	return m, tea.Batch(
		m.setToast(toastBusy, fmt.Sprintf("Fetching subscription %q%s...", name, via)),
		m.addProfileCmd(name, rawURL, m.profileUseProxy, m.profileAutoUse),
	)
}

func (m model) handleProfileModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		m.cancel()
		return m, tea.Quit
	case "esc":
		m.profileAddOpen = false
		m.profileNameInput.Blur()
		m.profileURLInput.Blur()
		return m, m.setToast(toastInfo, "Cancelled adding profile")
	case "tab", "down":
		cmd := m.setProfileFormFocus(m.profileFormFocus + 1)
		return m, cmd
	case "shift+tab", "up":
		cmd := m.setProfileFormFocus(m.profileFormFocus - 1)
		return m, cmd
	case " ":
		if m.profileFormFocus == 2 {
			m.profileUseProxy = !m.profileUseProxy
			return m, nil
		}
		if m.profileFormFocus == 3 {
			m.profileAutoUse = !m.profileAutoUse
			return m, nil
		}
	case "enter":
		if m.profileFormFocus == 0 {
			cmd := m.setProfileFormFocus(1)
			return m, cmd
		}
		return m.submitProfileForm()
	}

	var cmd tea.Cmd
	if m.profileFormFocus == 0 {
		m.profileNameInput, cmd = m.profileNameInput.Update(msg)
		return m, cmd
	}
	if m.profileFormFocus == 1 {
		m.profileURLInput, cmd = m.profileURLInput.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m model) handleProfileDeleteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	target := m.profileConfirmDel
	switch msg.String() {
	case "ctrl+c":
		m.cancel()
		return m, tea.Quit
	case "y", "enter":
		m.profileConfirmDel = ""
		m.busy = true
		return m, tea.Batch(
			m.setToast(toastBusy, fmt.Sprintf("Deleting profile %q...", target)),
			m.deleteProfileCmd(target),
		)
	case "n", "esc":
		m.profileConfirmDel = ""
		return m, m.setToast(toastInfo, "Cancelled delete")
	}
	return m, nil
}

func (m model) handleProfilesKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	switch msg.String() {
	case "up", "k":
		if m.profileCursor > 0 {
			m.profileCursor--
		}
		return m, nil, true
	case "down", "j":
		if m.profileCursor < len(m.profileNames)-1 {
			m.profileCursor++
		}
		return m, nil, true
	case "a":
		cmd := m.openAddProfileModal()
		return m, cmd, true
	case "enter":
		if name := m.selectedProfileName(); name != "" {
			m.busy = true
			return m, tea.Batch(m.setToast(toastBusy, fmt.Sprintf("Activating profile %q...", name)), m.useProfileCmd(name)), true
		}
		return m, nil, true
	case "u":
		if name := m.selectedProfileName(); name != "" {
			m.busy = true
			return m, tea.Batch(m.setToast(toastBusy, fmt.Sprintf("Updating profile %q...", name)), m.updateProfileCmd(name)), true
		}
		return m, nil, true
	case "U":
		if len(m.profileNames) > 0 {
			m.busy = true
			return m, tea.Batch(m.setToast(toastBusy, "Updating all subscriptions..."), m.updateAllProfilesCmd()), true
		}
		return m, nil, true
	case "d", "backspace":
		if name := m.selectedProfileName(); name != "" {
			m.profileConfirmDel = name
			return m, nil, true
		}
		return m, nil, true
	}
	return m, nil, false
}

func (m model) handleProfilesMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Button == tea.MouseButtonWheelUp {
		if m.profileCursor > 0 {
			m.profileCursor--
		}
		return m, nil
	}
	if msg.Button == tea.MouseButtonWheelDown {
		if m.profileCursor < len(m.profileNames)-1 {
			m.profileCursor++
		}
		return m, nil
	}
	if msg.Button != tea.MouseButtonLeft || msg.Action != tea.MouseActionPress {
		return m, nil
	}

	if m.profileAddOpen {
		switch {
		case zone.Get("prof:form:name").InBounds(msg):
			return m, m.setProfileFormFocus(0)
		case zone.Get("prof:form:url").InBounds(msg):
			return m, m.setProfileFormFocus(1)
		case zone.Get("prof:form:proxy").InBounds(msg):
			m.profileUseProxy = !m.profileUseProxy
			m.profileFormFocus = 2
			return m, nil
		case zone.Get("prof:form:autouse").InBounds(msg):
			m.profileAutoUse = !m.profileAutoUse
			m.profileFormFocus = 3
			return m, nil
		case zone.Get("prof:form:submit").InBounds(msg):
			return m.submitProfileForm()
		case zone.Get("prof:form:cancel").InBounds(msg):
			m.profileAddOpen = false
			m.profileNameInput.Blur()
			m.profileURLInput.Blur()
			return m, m.setToast(toastInfo, "Cancelled adding profile")
		}
		return m, nil
	}

	if m.profileConfirmDel != "" {
		switch {
		case zone.Get("prof:del:yes").InBounds(msg):
			target := m.profileConfirmDel
			m.profileConfirmDel = ""
			m.busy = true
			return m, tea.Batch(
				m.setToast(toastBusy, fmt.Sprintf("Deleting profile %q...", target)),
				m.deleteProfileCmd(target),
			)
		case zone.Get("prof:del:no").InBounds(msg):
			m.profileConfirmDel = ""
			return m, m.setToast(toastInfo, "Cancelled delete")
		}
	}

	switch {
	case zone.Get("prof:add").InBounds(msg):
		return m, m.openAddProfileModal()
	case zone.Get("prof:use").InBounds(msg):
		if name := m.selectedProfileName(); name != "" {
			m.busy = true
			return m, tea.Batch(m.setToast(toastBusy, fmt.Sprintf("Activating profile %q...", name)), m.useProfileCmd(name))
		}
		return m, nil
	case zone.Get("prof:update").InBounds(msg):
		if name := m.selectedProfileName(); name != "" {
			m.busy = true
			return m, tea.Batch(m.setToast(toastBusy, fmt.Sprintf("Updating profile %q...", name)), m.updateProfileCmd(name))
		}
		return m, nil
	case zone.Get("prof:updateall").InBounds(msg):
		if len(m.profileNames) > 0 {
			m.busy = true
			return m, tea.Batch(m.setToast(toastBusy, "Updating all subscriptions..."), m.updateAllProfilesCmd())
		}
		return m, nil
	case zone.Get("prof:delete").InBounds(msg):
		if name := m.selectedProfileName(); name != "" {
			m.profileConfirmDel = name
		}
		return m, nil
	}

	for i := range m.profileNames {
		if zone.Get(fmt.Sprintf("prof:row:%d", i)).InBounds(msg) {
			m.profileCursor = i
			return m, nil
		}
	}
	return m, nil
}

func cloneAppConfig(cfg *config.AppConfig, tunOn bool) *config.AppConfig {
	cp := *cfg
	cp.TunEnabled = tunOn
	cp.Profiles = make(map[string]config.ProfileMeta, len(cfg.Profiles))
	for k, v := range cfg.Profiles {
		cp.Profiles[k] = v
	}
	cp.CustomRules = append([]string(nil), cfg.CustomRules...)
	return &cp
}

func (m model) addProfileCmd(name, rawURL string, viaProxy, autoActivate bool) tea.Cmd {
	mgr := m.mgr
	client := m.client
	online := m.online
	cfgSnap := cloneAppConfig(m.cfg, m.tunOn)
	proxyPort := 0
	if viaProxy {
		proxyPort = cfgSnap.MixedPort
	}
	return func() tea.Msg {
		if mgr == nil {
			return actionResultMsg{err: fmt.Errorf("config manager unavailable")}
		}
		meta, err := config.FetchProfileWithProxy(mgr.Paths, name, rawURL, proxyPort)
		if err != nil {
			return actionResultMsg{err: err}
		}
		cfgSnap.Profiles[name] = meta
		if autoActivate || cfgSnap.ActiveProfile == "" {
			cfgSnap.ActiveProfile = name
		}
		if err := config.Save(mgr.Paths, cfgSnap); err != nil {
			return actionResultMsg{err: err}
		}

		reloaded := false
		if online && cfgSnap.ActiveProfile == name {
			if err := config.BuildRuntimeConfig(mgr.Paths, cfgSnap); err != nil {
				return actionResultMsg{err: err}
			}
			if err := client.ReloadConfig(mgr.Paths.RuntimeFile); err != nil {
				return actionResultMsg{err: fmt.Errorf("saved profile, hot-reload failed: %w", err)}
			}
			_ = client.CloseAllConnections()
			reloaded = true
		}

		msg := fmt.Sprintf("✓ Saved profile %q", name)
		if q := meta.QuotaSummary(); q != "" {
			msg += " (" + q + ")"
		}
		if reloaded {
			msg += " • hot-reloaded"
		}
		active := cfgSnap.ActiveProfile
		return actionResultMsg{
			status:           msg,
			kind:             toastSuccess,
			reload:           reloaded,
			refreshIP:        reloaded,
			setActiveProfile: &active,
			upsertProfile:    &profileUpsert{Name: name, Meta: meta},
		}
	}
}

func (m model) useProfileCmd(name string) tea.Cmd {
	mgr := m.mgr
	client := m.client
	online := m.online
	cfgSnap := cloneAppConfig(m.cfg, m.tunOn)
	return func() tea.Msg {
		if mgr == nil {
			return actionResultMsg{err: fmt.Errorf("config manager unavailable")}
		}
		if _, ok := cfgSnap.Profiles[name]; !ok {
			return actionResultMsg{err: fmt.Errorf("profile %q not found", name)}
		}
		cfgSnap.ActiveProfile = name
		if err := config.Save(mgr.Paths, cfgSnap); err != nil {
			return actionResultMsg{err: err}
		}
		reloaded := false
		if online {
			if err := config.BuildRuntimeConfig(mgr.Paths, cfgSnap); err != nil {
				return actionResultMsg{err: err}
			}
			if err := client.ReloadConfig(mgr.Paths.RuntimeFile); err != nil {
				return actionResultMsg{err: fmt.Errorf("hot-reload failed: %w", err)}
			}
			_ = client.CloseAllConnections()
			reloaded = true
		}
		msg := fmt.Sprintf("✓ Active profile → %q", name)
		if reloaded {
			msg += " (hot-reloaded)"
		}
		active := name
		return actionResultMsg{
			status:           msg,
			kind:             toastSuccess,
			reload:           reloaded,
			refreshIP:        reloaded,
			setActiveProfile: &active,
		}
	}
}

func (m model) updateProfileCmd(name string) tea.Cmd {
	mgr := m.mgr
	client := m.client
	online := m.online
	cfgSnap := cloneAppConfig(m.cfg, m.tunOn)
	return func() tea.Msg {
		if mgr == nil {
			return actionResultMsg{err: fmt.Errorf("config manager unavailable")}
		}
		meta, ok := cfgSnap.Profiles[name]
		if !ok || meta.URL == "" {
			return actionResultMsg{err: fmt.Errorf("profile %q has no subscription URL", name)}
		}
		newMeta, err := config.FetchProfileWithProxy(mgr.Paths, name, meta.URL, 0)
		if err != nil {
			return actionResultMsg{err: err}
		}
		cfgSnap.Profiles[name] = newMeta
		if err := config.Save(mgr.Paths, cfgSnap); err != nil {
			return actionResultMsg{err: err}
		}
		reloaded := false
		if online && cfgSnap.ActiveProfile == name {
			if err := config.BuildRuntimeConfig(mgr.Paths, cfgSnap); err != nil {
				return actionResultMsg{err: err}
			}
			if err := client.ReloadConfig(mgr.Paths.RuntimeFile); err != nil {
				return actionResultMsg{err: fmt.Errorf("profile saved, reload failed: %w", err)}
			}
			reloaded = true
		}
		msg := fmt.Sprintf("✓ Updated %q", name)
		if q := newMeta.QuotaSummary(); q != "" {
			msg += " (" + q + ")"
		}
		return actionResultMsg{
			status:        msg,
			kind:          toastSuccess,
			reload:        reloaded,
			refreshIP:     reloaded,
			upsertProfile: &profileUpsert{Name: name, Meta: newMeta},
		}
	}
}

func (m model) updateAllProfilesCmd() tea.Cmd {
	mgr := m.mgr
	client := m.client
	online := m.online
	cfgSnap := cloneAppConfig(m.cfg, m.tunOn)
	return func() tea.Msg {
		if mgr == nil {
			return actionResultMsg{err: fmt.Errorf("config manager unavailable")}
		}
		updated := make(map[string]config.ProfileMeta)
		total := 0
		for name, meta := range cfgSnap.Profiles {
			if meta.URL == "" {
				continue
			}
			total++
			newMeta, err := config.FetchProfileWithProxy(mgr.Paths, name, meta.URL, 0)
			if err != nil {
				continue
			}
			cfgSnap.Profiles[name] = newMeta
			updated[name] = newMeta
		}
		if total == 0 {
			return actionResultMsg{err: fmt.Errorf("no profiles with subscription URLs")}
		}
		if len(updated) == 0 {
			return actionResultMsg{err: fmt.Errorf("all %d profile updates failed", total)}
		}
		if err := config.Save(mgr.Paths, cfgSnap); err != nil {
			return actionResultMsg{err: err}
		}
		reloaded := false
		if online {
			if _, ok := updated[cfgSnap.ActiveProfile]; ok {
				if err := config.BuildRuntimeConfig(mgr.Paths, cfgSnap); err == nil {
					if err := client.ReloadConfig(mgr.Paths.RuntimeFile); err == nil {
						reloaded = true
					}
				}
			}
		}
		kind := toastSuccess
		if len(updated) < total {
			kind = toastWarn
		}
		return actionResultMsg{
			status:         fmt.Sprintf("✓ Updated %d/%d subscriptions", len(updated), total),
			kind:           kind,
			reload:         reloaded,
			refreshIP:      reloaded,
			upsertProfiles: updated,
		}
	}
}

func (m model) deleteProfileCmd(name string) tea.Cmd {
	mgr := m.mgr
	client := m.client
	online := m.online
	cfgSnap := cloneAppConfig(m.cfg, m.tunOn)
	return func() tea.Msg {
		if mgr == nil {
			return actionResultMsg{err: fmt.Errorf("config manager unavailable")}
		}
		wasActive := cfgSnap.ActiveProfile == name
		if err := config.DeleteProfile(mgr.Paths, cfgSnap, name); err != nil {
			return actionResultMsg{err: err}
		}
		reloaded := false
		if online && wasActive {
			if err := config.BuildRuntimeConfig(mgr.Paths, cfgSnap); err == nil {
				if err := client.ReloadConfig(mgr.Paths.RuntimeFile); err == nil {
					_ = client.CloseAllConnections()
					reloaded = true
				}
			}
		}
		active := cfgSnap.ActiveProfile
		return actionResultMsg{
			status:           fmt.Sprintf("✓ Deleted profile %q", name),
			kind:             toastWarn,
			reload:           reloaded,
			refreshIP:        reloaded,
			setActiveProfile: &active,
			deleteProfile:    name,
		}
	}
}

func (m model) renderProfiles(w, leftBoxW, rightBoxW, bodyH int) string {
	leftActions := strings.Join([]string{
		zone.Mark("prof:add", btnAccentStyle.Render("+ Add Profile")),
		zone.Mark("prof:use", btnStyle.Render("Activate")),
		zone.Mark("prof:update", btnStyle.Render("Update")),
		zone.Mark("prof:updateall", btnStyle.Render("Update All")),
		zone.Mark("prof:delete", btnStyle.Render("Delete")),
	}, "  ")
	countBadge := dimStyle.Render(fmt.Sprintf("%d saved", len(m.profileNames)))
	actionRow := joinLeftRight(leftActions, countBadge, w)

	paneInnerH := bodyH - 4
	if paneInnerH < 6 {
		paneInnerH = 6
	}

	// Left Pane: Saved Subscriptions
	lw := leftBoxW - 2
	leftLines := []string{
		joinLeftRight(cardTitleStyle.Render("Subscriptions"), dimStyle.Render("active ●"), lw),
		dimStyle.Render(strings.Repeat("─", lw)),
	}
	if len(m.profileNames) == 0 {
		leftLines = append(leftLines,
			dimStyle.Render("No subscriptions saved yet."),
			dimStyle.Render("Press 'a' or click [+ Add Profile]."),
		)
	} else {
		maxRows := paneInnerH - 2
		for i, name := range m.profileNames {
			if i >= maxRows {
				break
			}
			isActive := name == m.cfg.ActiveProfile
			isSel := i == m.profileCursor
			prefix := "  "
			if isActive {
				prefix = "● "
			}
			meta := m.cfg.Profiles[name]
			tag := meta.UpdatedAt.Format("01-02")
			if meta.Total > 0 {
				used := meta.Upload + meta.Download
				tag = fmt.Sprintf("%d%%", used*100/meta.Total)
			}
			nameMax := lw - lipgloss.Width(tag) - 4
			if nameMax < 6 {
				nameMax = 6
			}
			dispName := ansi.Truncate(cleanDisplay(name), nameMax, "…")
			var row string
			if isSel {
				row = selectedRowStyle.Render(joinLeftRight(prefix+dispName, tag, lw))
			} else {
				pfxStyled := "  "
				if isActive {
					pfxStyled = activeMarkStyle.Render("● ")
				}
				row = joinLeftRight(pfxStyled+rowTextStyle.Render(dispName), dimStyle.Render(tag), lw)
			}
			leftLines = append(leftLines, zone.Mark(fmt.Sprintf("prof:row:%d", i), row))
		}
	}
	leftStyle := paneBorderInactive.Width(leftBoxW).Height(paneInnerH).MaxHeight(paneInnerH + 2)
	if !m.profileAddOpen {
		leftStyle = paneBorderActive.Width(leftBoxW).Height(paneInnerH).MaxHeight(paneInnerH + 2)
	}
	leftPane := leftStyle.Render(strings.Join(leftLines, "\n"))

	// Right Pane: Add Form, Delete Confirm, or Profile Details
	rw := rightBoxW - 2
	var rightLines []string
	if m.profileAddOpen {
		rightLines = m.renderProfileAddForm(rw)
	} else if m.profileConfirmDel != "" {
		rightLines = []string{
			cardTitleStyle.Render("Confirm Delete"),
			dimStyle.Render(strings.Repeat("─", rw)),
			delayBadStyle.Render(fmt.Sprintf("Delete subscription %q and its local YAML file?", m.profileConfirmDel)),
			"",
			zone.Mark("prof:del:yes", pillOfflineStyle.Render("Confirm Delete (y)")) + "   " +
				zone.Mark("prof:del:no", btnStyle.Render("Cancel (n)")),
		}
	} else {
		rightLines = m.renderProfileDetail(rw)
	}

	if len(rightLines) > paneInnerH {
		rightLines = rightLines[:paneInnerH]
	}
	rightStyle := paneBorderInactive.Width(rightBoxW).Height(paneInnerH).MaxHeight(paneInnerH + 2)
	if m.profileAddOpen || m.profileConfirmDel != "" {
		rightStyle = paneBorderActive.Width(rightBoxW).Height(paneInnerH).MaxHeight(paneInnerH + 2)
	}
	rightPane := rightStyle.Render(strings.Join(rightLines, "\n"))

	panes := lipgloss.JoinHorizontal(lipgloss.Top, leftPane, " ", rightPane)
	return lipgloss.JoinVertical(lipgloss.Left, actionRow, "", panes)
}

func (m model) renderProfileAddForm(rw int) []string {
	fieldLabel := func(idx int, label string) string {
		if m.profileFormFocus == idx {
			return exitLabelStyle.Bold(true).Render("▸ " + label)
		}
		return kvKeyStyle.Render("  " + label)
	}
	checkbox := func(idx int, checked bool, label string) string {
		box := "[ ]"
		if checked {
			box = "[x]"
		}
		txt := fmt.Sprintf("%s %s", box, label)
		if m.profileFormFocus == idx {
			return segActiveStyle.Render("▸ " + txt)
		}
		return rowTextStyle.Render("  " + txt)
	}

	nameView := zone.Mark("prof:form:name", m.profileNameInput.View())
	urlView := zone.Mark("prof:form:url", m.profileURLInput.View())
	proxyCheck := zone.Mark("prof:form:proxy", checkbox(2, m.profileUseProxy, fmt.Sprintf("Fetch via local proxy (127.0.0.1:%d)", m.cfg.MixedPort)))
	autoCheck := zone.Mark("prof:form:autouse", checkbox(3, m.profileAutoUse, "Activate & hot-reload immediately"))
	buttons := zone.Mark("prof:form:submit", btnAccentStyle.Render("Save & Fetch (Enter)")) + "   " +
		zone.Mark("prof:form:cancel", btnStyle.Render("Cancel (Esc)"))

	return []string{
		joinLeftRight(cardTitleStyle.Render("Import Clash Subscription"), dimStyle.Render("Tab: next • Esc: cancel"), rw),
		dimStyle.Render(strings.Repeat("─", rw)),
		fieldLabel(0, "Profile Name:"),
		"  " + nameView,
		fieldLabel(1, "Clash YAML URL:"),
		"  " + urlView,
		"",
		proxyCheck,
		autoCheck,
		"",
		buttons,
	}
}

func (m model) renderProfileDetail(rw int) []string {
	name := m.selectedProfileName()
	if name == "" {
		return []string{
			cardTitleStyle.Render("Subscription Details"),
			dimStyle.Render(strings.Repeat("─", rw)),
			dimStyle.Render("No profile selected."),
			"",
			dimStyle.Render("Press 'a' or click [+ Add Profile] to import a Clash YAML subscription."),
			dimStyle.Render("Or run CLI: manta sub add main \"https://...\""),
		}
	}

	meta := m.cfg.Profiles[name]
	statusBadge := switchOffStyle.Render("SAVED")
	if name == m.cfg.ActiveProfile {
		statusBadge = switchOnStyle.Render("● ACTIVE")
	}

	filePath := fmt.Sprintf("~/.config/manta/profiles/%s.yaml", name)
	if m.mgr != nil {
		filePath = m.mgr.Paths.ProfilePath(name)
	}

	updatedStr := "-"
	if !meta.UpdatedAt.IsZero() {
		updatedStr = meta.UpdatedAt.Format("2006-01-02 15:04:05")
	}

	expireStr := dimStyle.Render("Unknown / Unlimited")
	if meta.Expire > 0 {
		expTime := time.Unix(meta.Expire, 0)
		daysLeft := int(time.Until(expTime).Hours() / 24)
		txt := expTime.Format("2006-01-02")
		switch {
		case time.Now().After(expTime):
			expireStr = delayBadStyle.Render(txt + " (EXPIRED)")
		case daysLeft <= 7:
			expireStr = delayMedStyle.Render(fmt.Sprintf("%s (%dd left)", txt, daysLeft))
		default:
			expireStr = delayGoodStyle.Render(fmt.Sprintf("%s (%dd left)", txt, daysLeft))
		}
	}

	quotaStr := dimStyle.Render("Not provided by server")
	barStr := ""
	if meta.Total > 0 {
		used := meta.Upload + meta.Download
		pct := int(used * 100 / meta.Total)
		if pct > 100 {
			pct = 100
		}
		quotaStr = kvValStyle.Render(fmt.Sprintf("%.1f GB / %.1f GB (%d%%)", float64(used)/(1<<30), float64(meta.Total)/(1<<30), pct))
		barW := 24
		filled := pct * barW / 100
		if filled > barW {
			filled = barW
		}
		barStyle := delayGoodStyle
		if pct >= 90 {
			barStyle = delayBadStyle
		} else if pct >= 70 {
			barStyle = delayMedStyle
		}
		barStr = barStyle.Render(strings.Repeat("█", filled)) + dimStyle.Render(strings.Repeat("░", barW-filled))
	}

	lines := []string{
		joinLeftRight(cardTitleStyle.Render(cleanDisplay(name)), statusBadge, rw),
		dimStyle.Render(strings.Repeat("─", rw)),
		kvLine("Source", config.MaskURL(meta.URL), rw),
		kvLine("Updated", updatedStr, rw),
		kvLine("Expires", expireStr, rw),
		kvLine("Quota", quotaStr, rw),
	}
	if barStr != "" {
		lines = append(lines, kvLineRaw("Usage Bar", barStr))
	}
	lines = append(lines,
		kvLine("File", filePath, rw),
		"",
		dimStyle.Render("Enter: Activate & hot-reload • u: Update • U: Update all • d: Delete"),
	)
	return lines
}
