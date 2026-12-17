package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/apoindevster/TailShare/cli/internal/share"
	"github.com/charmbracelet/x/ansi"
)

var (
	cyan      = lipgloss.Color("#56F5EF")
	pink      = lipgloss.Color("#FF71C7")
	violet    = lipgloss.Color("#939AFF")
	orange    = lipgloss.Color("#FFAF68")
	lineColor = lipgloss.Color("#675A85")
	ink       = lipgloss.Color("#100E20")
	bright    = lipgloss.NewStyle().Bold(true).Foreground(cyan)
	hot       = lipgloss.NewStyle().Bold(true).Foreground(pink)
	warn      = lipgloss.NewStyle().Foreground(orange)
	dim       = lipgloss.NewStyle().Foreground(lipgloss.Color("#B1AECA"))
	selected  = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("#17353E")).Foreground(cyan)
	tab       = lipgloss.NewStyle().Bold(true).Background(cyan).Foreground(ink)
)

func cut(s string, width int) string { return ansi.Truncate(s, max(1, width), "…") }
func column(s string, width int) string {
	s = cut(s, width)
	return s + strings.Repeat(" ", max(0, width-lipgloss.Width(s)))
}
func pair(a, b string, width int) string {
	return column(a, max(1, width-lipgloss.Width(b))) + b
}
func ttl(s share.Summary) string {
	if closed(s) {
		return "Ended"
	}
	if s.Expires == 0 {
		return "Never"
	}
	d := time.Until(time.UnixMilli(s.Expires))
	if d <= 0 {
		return "Expired"
	}
	if d >= 24*time.Hour {
		return fmt.Sprintf("%dd %dh", int(d.Hours()/24), int(d.Hours())%24)
	}
	if d >= time.Hour {
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
	if d >= time.Minute {
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%ds", int(d.Seconds()))
}
func shortcuts(s string) string {
	var items []string
	for _, v := range strings.Split(s, "|") {
		k, t, _ := strings.Cut(v, " ")
		items = append(items, hot.Render(k)+" "+t)
	}
	return strings.Join(items, "   ")
}
func window(i, n, size int) (int, int) {
	start := min(max(0, i-size/2), max(0, n-size))
	return start, min(n, start+size)
}
func (m *model) track(t share.Transfer, w int) string {
	p := float64(t.Bytes) / float64(max(1, t.Size))
	speed := float64(t.Bytes-t.Offset) / max(.1, time.Since(time.UnixMilli(t.Started)).Seconds())
	suffix := fmt.Sprintf(" %3.0f%%  %s/s", p*100, bytesText(int64(speed)))
	bar := m.bar
	bar.SetWidth(max(4, w-lipgloss.Width(suffix)-1))
	return bar.ViewAs(p) + suffix
}
func (m *model) shares(w, h int) (string, string) {
	if len(m.result.Shares) == 0 {
		if !m.online {
			return dim.Render("Connecting to the local daemon…"), "3 Daemon|q Detach"
		}
		return bright.Render("No shares yet.") + "\n\nChoose a file or folder with n. New files in a shared folder will become available automatically.", "n New share|q Detach"
	}
	cols := func(name, contents, expires, visits, state string) string {
		detail := ""
		if w >= 74 {
			detail = column(contents, 13)
		}
		return column(name, w-33-lipgloss.Width(detail)) + detail + column(expires, 11) + column(visits, 11) + column(state, 11)
	}
	lines := []string{dim.Render(cols("  SHARE", "CONTENTS", "EXPIRES", "VISITS", "STATE"))}
	start, end := window(m.index, len(m.result.Shares), max(1, h-9))
	for i := start; i < end; i++ {
		s := m.result.Shares[i]
		contents := "Live"
		if s.Files >= 0 {
			contents = fmt.Sprintf("%d files", s.Files)
			if s.Files == 1 {
				contents = "1 file"
			}
		}
		marker := "  "
		if i == m.index {
			marker = "▶ "
		}
		label := s.State
		if i != m.index {
			if closed(s) {
				label = dim.Render(label)
			} else if label == "Paused" || label == "Retrying" {
				label = warn.Render(label)
			} else {
				label = bright.Render(label)
			}
		}
		row := cols(marker+clean(s.Name), contents, ttl(s), visit(s), label)
		if i == m.index {
			row = selected.Render(row)
		}
		lines = append(lines, row)
	}
	s := *m.current()
	path := s.Sources[0].Path
	if len(s.Sources) > 1 {
		path += fmt.Sprintf("  +%d", len(s.Sources)-1)
	}
	detail := []string{pair(hot.Render(clean(s.Name)), dim.Render(s.ID), w-4), cut(clean(path), w-4), dim.Render(cut("Read only · "+when(s.Expires)+" · "+visit(s)+" visits", w-4))}
	for _, t := range m.result.Transfers {
		if t.ShareID == s.ID && t.State == "Sending" {
			detail = append(detail, cut(clean(t.Path), w-4), m.track(t, w-4))
			break
		}
	}
	lines = append(lines, lipgloss.NewStyle().Border(lipgloss.NormalBorder()).BorderForeground(lineColor).Padding(0, 1).Width(w).Render(strings.Join(detail, "\n")))
	keys := "↑↓ Select|↵ Details|l Link & key"
	if s.Expires != 0 {
		keys += "|e Extend"
	}
	if s.State == "Paused" {
		keys += "|p Resume"
	} else {
		keys += "|p Pause"
	}
	keys += "|r Revoke|q Detach"
	if closed(s) {
		keys = "↑↓ Select|r Remove from history|n New share|q Detach"
	}
	return strings.Join(lines, "\n"), keys
}
func (m *model) reviewLines() []string {
	var lines []string
	for i, path := range m.selected {
		row := fmt.Sprintf("%2d  %s", i+1, clean(path))
		lines = append(lines, strings.Split(ansi.Hardwrap(row, max(1, m.w-4), true), "\n")...)
	}
	return lines
}

func (m *model) credentials() []string {
	link, key := "••••••••••••••••", "••••••••••••••••"
	if base, _, ok := strings.Cut(m.link.Link, "#"); ok {
		link = base + "#" + link
	}
	if m.reveal {
		link, key = m.link.Link, m.link.Key
	}
	text := hot.Render("Browser link") + "  " + dim.Render("Download confirmation") + "\n" + bright.Render(link) + "\n\n" + hot.Render("Share key") + "  " + dim.Render("Browse files") + "\n" + key
	return strings.Split(ansi.Hardwrap(text, max(1, m.w-4), true), "\n")
}

func (m *model) body(w, h int) (string, string) {
	switch m.screen {
	case "shares":
		return m.shares(w, h)
	case "daemon":
		state := "Stopped"
		if m.online {
			state = "Running"
		}
		startup := "Disabled"
		if m.serviceStatus.Enabled {
			startup = "Enabled"
		}
		if !m.serviceStatus.Installed {
			startup = "Not installed"
		}
		if m.serviceStatus.unavailable {
			startup = "Unavailable"
		}
		return hot.Render("Background service") + "\n\nDaemon          " + bright.Render(state) + "\nStart at login  " + startup + "\nScope           Current user\n\n" + dim.Render("Stopping the service takes all links offline.\nExpiry clocks keep running. Detaching leaves the service alone."), "i Install|s Start/stop|a Toggle autostart|1 Shares|q Detach"
	case "transfers":
		lines := []string{hot.Render("Transfers") + "   " + dim.Render("Sent bytes · recent 20 attempts")}
		for _, t := range m.result.Transfers[min(m.scroll, len(m.result.Transfers)):] {
			if len(lines)+3 > h {
				break
			}
			lines = append(lines, pair(clean(t.Path), bright.Render(t.State), w), dim.Render(fmt.Sprintf("%s · Recipient %d · %s / %s", t.ShareID, t.Recipient, bytesText(t.Bytes), bytesText(t.Size))))
			if t.State == "Sending" {
				lines = append(lines, m.track(t, w))
			}
		}
		if len(lines) == 1 {
			lines = append(lines, "No uploads yet.")
		}
		return strings.Join(lines, "\n"), "↑↓ Scroll|1 Shares|q Detach"
	case "pick":
		title := hot.Render("New live share  /  1 of 3")
		keys := "↑↓ Move|←→ Browse|/ Filter|Space Toggle|c Next|Esc Back"
		if w < 66 {
			keys = "↑↓ Move|←→ Open|/ Filter|Space Mark|c Next"
		}
		location := clean(m.dir)
		if location == "" {
			location = "Local drives · Enter to open"
		}
		if m.remote {
			location = "SSH host · " + location
		}
		lines := []string{title, cut(location, w)}
		if m.hasFilter() {
			count := fmt.Sprintf("%d of %d", len(m.choices), len(m.dirEntries))
			lines[0] = pair(title, dim.Render(count), w)
			lines = append(lines, cut(m.filter.View(), w))
			keys = "↑↓ Move|←→ Browse|/ Edit|Space Toggle|c Next|Esc Clear"
			if w < 64 {
				keys = "/ Edit|Space Mark|c Next|Esc Clear"
			}
			if m.filter.Focused() {
				keys = "↑↓ Move|Enter Apply|Esc Clear"
			}
		}
		start, end := window(m.cursor, len(m.choices), max(1, h-len(lines)-2))
		for i := start; i < end; i++ {
			mark := "[ ] "
			if slices.Contains(m.selected, filepath.Join(m.dir, m.choices[i])) {
				mark = "[×] "
			}
			row := column(mark+clean(m.choices[i]), w)
			if i == m.cursor {
				row = selected.Render(row)
			}
			lines = append(lines, row)
		}
		if len(m.choices) == 0 {
			empty := "No visible files."
			if m.filter.Value() != "" {
				empty = "No matching files or folders."
			}
			lines = append(lines, dim.Render(empty))
		}
		lines = append(lines, bright.Render(fmt.Sprintf("%d selected", len(m.selected))), warn.Render("New and edited files will be shared automatically."))
		return strings.Join(lines, "\n"), keys
	case "review":
		lines := []string{hot.Render("Review sources  /  2 of 3"), warn.Render("Includes future additions and edits."), dim.Render("Hidden files and links are excluded."), ""}
		sources := m.reviewLines()
		start := min(m.scroll, max(0, len(sources)-max(1, h-4)))
		lines = append(lines, sources[start:min(len(sources), start+max(1, h-4))]...)
		return strings.Join(lines, "\n"), "↑↓ Scroll|Enter Configure expiry|Esc Edit selection"
	case "inspect":
		s := m.link.Shares[0]
		lines := []string{hot.Render(clean(s.Name)), fmt.Sprintf("%d files · %s · %d connected", s.Files, bytesText(s.Size), s.Connected), "Expires  " + when(s.Expires), "", "Live sources"}
		for _, p := range s.Sources[min(m.scroll, len(s.Sources)):] {
			if len(lines) >= h {
				break
			}
			lines = append(lines, cut(clean(p.Path), w))
		}
		return strings.Join(lines, "\n"), "↑↓ Scroll|Esc Back"
	case "form":
		title := "Extend invitation  /  " + m.confirmID
		if m.creating {
			title = fmt.Sprintf("New live share  /  3 of 3  ·  %d selected", len(m.selected))
		}
		if m.form == nil {
			return title, "Ctrl+C Detach"
		}
		return hot.Render(title) + "\n" + m.form.View(), "Enter Next / submit|Shift+Tab Previous|Esc Back"
	case "link":
		lines := m.credentials()
		start := min(m.scroll, max(0, len(lines)-h))
		return strings.Join(lines[start:], "\n"), "c Copy link|k Copy key|v Reveal/hide|↑↓ Scroll|Esc Back"
	case "confirm":
		line := "This interrupts current transfers."
		if m.confirm == "remove" {
			line = "Only the ended share record will be deleted."
		}
		if m.confirm == "revoke" {
			line = "The link and key will stop working permanently."
		}
		if m.confirm == "stop" {
			line = "All links go offline. Local files stay on disk."
		}
		return warn.Render(strings.ToUpper(m.confirm)+" "+m.confirmID+"?") + "\n\n" + line, "y Confirm|Esc Cancel"
	}
	return "", ""
}
func (m *model) View() tea.View {
	w := max(1, m.w-4)
	h := max(1, m.h-10)
	logo := bright.Render("TAIL") + hot.Render("SHARE")
	state := warn.Render("○ Daemon offline")
	if m.online {
		state = bright.Render("● Daemon running")
	}
	if m.remote {
		state = hot.Render("SSH · ") + state
	}
	var tabs []string
	for i, t := range []string{"shares", "transfers", "daemon"} {
		label := fmt.Sprintf(" %d %s ", i+1, strings.ToUpper(t))
		if t == m.screen {
			label = tab.Render(label)
		} else {
			label = dim.Render(label)
		}
		tabs = append(tabs, label)
	}
	banner := pair(logo, state, w) + "\n"
	if w >= 74 && m.h >= 24 {
		banner = pair(bright.Render("▀█▀ ▄▀█ █ █   ")+hot.Render("█▀ █ █ ▄▀█ █▀█ █▀▀"), state, w) + "\n" +
			bright.Render(" █  █▀█ █ █▄▄ ") + hot.Render("▄█ █▀█ █▀█ █▀▄ ██▄")
	}
	header := banner + "\n" + pair(strings.Join(tabs, " "), bright.Render("n New share"), w) + "\n" + dim.Render(strings.Repeat("─", w))
	body, keys := m.body(w, h)
	notice := m.notice
	if notice == "" && m.screen == "pick" {
		if m.filter.Focused() {
			notice = "Type part of a name. Spaces are included."
		} else if m.hasFilter() {
			notice = "Selections persist · . Select the entire folder"
		} else {
			notice = ". Select this entire folder · Esc Back"
		}
	}
	if notice == "" {
		notice = "Detaching leaves the daemon running."
	}
	footer := dim.Render(strings.Repeat("─", w)) + "\n" + shortcuts(keys) + "\n" + dim.Render(cut(clean(notice), w))
	content := header + "\n" + lipgloss.NewStyle().Width(w).Height(h).MaxHeight(h).Render(body) + "\n" + footer
	if m.w < 54 || m.h < 20 {
		content = "TailShare · enlarge terminal to 54 × 20\nCtrl+C detaches the manager."
	}
	v := tea.NewView(lipgloss.NewStyle().Padding(1, 2).Width(m.w).MaxHeight(m.h).Render(content))
	v.AltScreen = true
	v.WindowTitle = "TailShare"
	return v
}
