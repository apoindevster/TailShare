package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/progress"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/apoindevster/TailShare/cli/internal/share"
	"golang.org/x/text/unicode/norm"
)

// The terminal owns presentation state only. All filesystem, service and
// socket work runs in commands, including while an input has keyboard focus.
type model struct {
	paths                         share.Paths
	w, h, index, scroll           int
	screen, notice                string
	online, busy, reveal, remote  bool
	result                        share.Result
	link                          share.Result
	currentID, confirm, confirmID string
	serviceStatus                 serviceInfo
	dir                           string
	dirEntries                    []string
	searchNames, filtered         []string
	choices                       []string
	filter                        textinput.Model
	selected                      []string
	cursor                        int
	form                          *huh.Form
	name, expiry, limit           string
	creating                      bool
	bar                           progress.Model
	revision                      uint64
}
type poll struct{}
type snapshot struct {
	result   share.Result
	err      error
	revision uint64
}
type commandDone struct {
	action, id string
	result     share.Result
	text       string
	err        error
}
type directory struct {
	path  string
	files []string
	err   error
}

func newUI(paths share.Paths) *model {
	bar := progress.New(progress.WithColors(cyan, violet, pink), progress.WithoutPercentage())
	bar.Full = '█'
	bar.Empty = '░'
	bar.EmptyColor = lineColor
	filter := textinput.New()
	filter.Prompt = "/ "
	filter.Placeholder = "Filter files and folders"
	filter.CharLimit = 255
	filter.SetWidth(80 - 7)
	styles := filter.Styles()
	styles.Focused.Prompt, styles.Blurred.Prompt = hot, hot
	styles.Focused.Placeholder, styles.Blurred.Text = dim, bright
	styles.Cursor.Color, styles.Cursor.Blink = cyan, false
	filter.SetStyles(styles)
	return &model{paths: paths, w: 80, h: 24, screen: "shares", bar: bar, filter: filter}
}
func statusCmd() tea.Msg {
	info, err := serviceStatus()
	info.unavailable = err != nil
	return info
}

func (m *model) load() tea.Cmd {
	paths, revision := m.paths, m.revision
	return func() tea.Msg {
		r, err := share.Call(paths, share.Request{Action: "list"})
		return snapshot{r, err, revision}
	}
}
func (m *model) Init() tea.Cmd { return tea.Batch(m.load(), statusCmd) }
func (m *model) current() *share.Summary {
	if m.index < 0 || m.index >= len(m.result.Shares) {
		return nil
	}
	return &m.result.Shares[m.index]
}
func (m *model) issue(q share.Request) tea.Cmd {
	m.busy = true
	m.notice = "Working…"
	paths := m.paths
	return func() tea.Msg {
		r, e := share.Call(paths, q)
		return commandDone{action: q.Action, id: q.ID, result: r, err: e}
	}
}
func (m *model) control(action string) tea.Cmd {
	m.busy = true
	m.notice = "Updating user service…"
	return func() tea.Msg {
		txt, e := service([]string{action})
		return commandDone{action: "service", text: txt, err: e}
	}
}
func (m *model) readDir(path string) tea.Cmd {
	m.dir = path
	m.filter.Blur()
	m.filter.Reset()
	m.dirEntries = nil
	m.searchNames, m.filtered = nil, nil
	m.choices = nil
	m.cursor = 0
	return func() tea.Msg {
		if path == "" {
			return drives()
		}
		files, err := share.PickerEntries(path)
		d := directory{path: path, err: err}
		for _, f := range files {
			if !share.PickerVisible(f) {
				continue
			}
			name := f.Name()
			if f.IsDir() {
				name += "/"
			}
			d.files = append(d.files, name)
		}
		return d
	}
}

// Keep the selection in absolute paths. The filter only changes the rows
// available for navigation, including when a directory read finishes late.
func (m *model) filterChoices() {
	var current string
	if len(m.choices) > 0 {
		current = m.choices[m.cursor]
	}
	m.choices = m.dirEntries
	if query := searchName(m.filter.Value()); query != "" {
		// Build this only if the user filters. Keep original disk spellings in
		// the selection, including decomposed names returned by macOS.
		if m.searchNames == nil {
			m.searchNames = make([]string, len(m.dirEntries))
			for i, name := range m.dirEntries {
				m.searchNames[i] = searchName(name)
			}
		}
		m.filtered = m.filtered[:0]
		for i, name := range m.searchNames {
			if strings.Contains(name, query) {
				m.filtered = append(m.filtered, m.dirEntries[i])
			}
		}
		m.choices = m.filtered
	}
	m.cursor = 0
	if current != "" {
		m.cursor = max(0, slices.Index(m.choices, current))
	}
}

func searchName(name string) string { return strings.ToLower(norm.NFC.String(name)) }

func (m *model) hasFilter() bool {
	return m.filter.Focused() || m.filter.Value() != ""
}

func (m *model) policy(create bool) tea.Cmd {
	m.screen = "form"
	m.creating = create
	fields := []huh.Field{}
	if create {
		m.name = clean(filepath.Base(m.selected[0]))
		if len(m.selected) > 1 {
			m.name = fmt.Sprintf("Selection of %d items", len(m.selected))
		}
		m.expiry = "24h"
		m.limit = "1"
		fields = append(fields, huh.NewInput().Title("Share name").Value(&m.name).Validate(huh.ValidateNotEmpty()))
	} else {
		m.expiry = "1h"
	}
	title := "Extend by"
	if create {
		title = "Expire after"
	}
	fields = append(fields, huh.NewInput().Title(title+"  ·  15m / 24h / 7d / 30d / never / RFC3339").Value(&m.expiry).Validate(func(v string) error { _, _, err := parseTime(v); return err }))
	if create {
		fields = append(fields, huh.NewInput().Title("Recipient visits  ·  0 for unlimited").Value(&m.limit).Validate(func(v string) error {
			n, e := strconv.Atoi(v)
			if e != nil || n < 0 || n > 1000 {
				return errors.New("choose 0 to 1000")
			}
			return nil
		}))
	}
	m.form = huh.NewForm(huh.NewGroup(fields...)).WithTheme(huh.ThemeFunc(huh.ThemeDracula)).WithWidth(max(30, m.w-6)).WithHeight(max(8, m.h-10))
	return m.form.Init()
}
func (m *model) ask(action, id string) {
	m.confirm = action
	m.confirmID = id
	m.screen = "confirm"
}
func (m *model) back() {
	m.screen = "shares"
	m.currentID = ""
	m.confirm = ""
	m.confirmID = ""
	m.form = nil
	m.link = share.Result{}
	m.reveal = false
	m.scroll = 0
}
func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.w = v.Width
		m.h = v.Height
		m.filter.SetWidth(max(1, m.w-7))
		m.filter.SetCursor(m.filter.Position())
		if m.form != nil {
			m.form = m.form.WithWidth(max(30, m.w-6)).WithHeight(max(8, m.h-10))
		}
	case poll:
		return m, m.load()
	case snapshot:
		if v.revision != m.revision {
			return m, m.load()
		}
		id := m.currentID
		if s := m.current(); id == "" && s != nil {
			id = s.ID
		}
		m.result = v.result
		m.online = v.err == nil
		if v.err != nil && m.screen != "daemon" && !m.busy {
			m.back()
			m.screen = "daemon"
			m.notice = clean(v.err.Error())
		}
		if v.err == nil {
			m.index = max(0, min(m.index, len(m.result.Shares)-1))
			for i, s := range m.result.Shares {
				if s.ID == id {
					m.index = i
					m.currentID = ""
					break
				}
			}
			if m.screen == "link" {
				s := m.current()
				if s == nil || s.ID != id || closed(*s) || s.State == "Paused" || s.Limit > 0 && s.Uses >= s.Limit {
					m.back()
					m.notice = "Invitation unavailable."
				}
			}
		}
		return m, tea.Tick(time.Second, func(time.Time) tea.Msg { return poll{} })
	case serviceInfo:
		m.serviceStatus = v
		return m, nil
	case commandDone:
		m.busy = false
		m.revision++
		m.notice = ""
		if v.err != nil {
			m.notice = clean(v.err.Error())
			if m.screen == "form" {
				m.screen = "shares"
				if m.creating {
					m.screen = "pick"
				}
			}
			return m, nil
		}
		switch v.action {
		case "service":
			m.screen = "daemon"
			m.notice = v.text
			return m, statusCmd
		case "share", "links":
			m.screen = "link"
			m.reveal = false
			m.link = v.result
			m.currentID = v.id
			if v.action == "share" {
				m.currentID = v.result.Shares[0].ID
				m.result.Shares = append(v.result.Shares, m.result.Shares...)
				m.index = 0
			}
			m.notice = "Treat the link and key as secrets."
		case "inspect":
			m.screen = "inspect"
			m.scroll = 0
			m.link = v.result
		default:
			m.back()
			m.notice = "Share updated."
		}
		return m, nil
	case directory:
		if m.screen == "pick" && m.dir == v.path {
			m.dirEntries = v.files
			m.searchNames, m.filtered = nil, nil
			m.filterChoices()
			if v.err != nil {
				m.notice = "Cannot read directory."
			}
		}
		return m, nil
	case tea.KeyPressMsg:
		k := v.String()
		if k == "ctrl+c" {
			return m, tea.Quit
		}
		if m.busy {
			return m, nil
		}
		if m.screen == "pick" && m.hasFilter() {
			if k == "esc" {
				m.filter.Blur()
				m.filter.Reset()
				m.filterChoices()
				m.notice = ""
				return m, nil
			}
			if m.filter.Focused() {
				switch k {
				case "enter":
					m.filter.Blur()
					return m, nil
				case "up", "down":
					return m, m.key(k)
				}
				// Send printable shortcuts, spaces and editing keys to the input.
				break
			}
		}
		if k == "esc" {
			was := m.screen
			serviceStop := m.confirm == "stop"
			m.back()
			m.notice = ""
			if was == "review" {
				m.screen = "pick"
			}
			if was == "form" && m.creating {
				m.screen = "review"
			}
			if serviceStop {
				m.screen = "daemon"
			}
			return m, nil
		}
		if m.screen != "form" {
			m.notice = ""
			return m, m.key(k)
		}
	}
	if m.screen == "pick" && m.filter.Focused() {
		before := m.filter.Value()
		var cmd tea.Cmd
		m.filter, cmd = m.filter.Update(msg)
		if m.filter.Value() != before {
			m.filterChoices()
		}
		return m, cmd
	}
	if m.screen == "form" && m.form != nil && !m.busy {
		next, cmd := m.form.Update(msg)
		if form, ok := next.(*huh.Form); ok {
			m.form = form
		}
		if m.form.State == huh.StateAborted {
			m.back()
			return m, nil
		}
		if m.form.State == huh.StateCompleted {
			duration, until, err := parseTime(m.expiry)
			if err != nil {
				m.notice = err.Error()
				return m, nil
			}
			q := share.Request{Action: "extend", ID: m.confirmID, Duration: duration, Until: until}
			if m.creating {
				q.Action = "share"
				q.ID = ""
				q.Paths = slices.Clone(m.selected)
				q.Name = m.name
				q.Limit, _ = strconv.Atoi(m.limit)
			}
			m.form = nil
			return m, m.issue(q)
		}
		return m, cmd
	}
	return m, nil
}
func (m *model) key(k string) tea.Cmd {
	if k == "q" {
		return tea.Quit
	}
	if m.screen == "confirm" {
		if k == "y" {
			action, id := m.confirm, m.confirmID
			m.back()
			if action == "stop" {
				m.screen = "daemon"
				return m.control("stop")
			}
			return m.issue(share.Request{Action: action, ID: id})
		}
		if k == "n" {
			m.back()
		}
		return nil
	}
	if m.screen == "pick" {
		choice := ""
		if len(m.choices) > 0 {
			choice = m.choices[m.cursor]
		}
		switch k {
		case "/":
			m.filter.CursorEnd()
			return m.filter.Focus()
		case "up", "k":
			m.cursor = max(0, m.cursor-1)
		case "down", "j":
			m.cursor = max(0, min(m.cursor+1, len(m.choices)-1))
		case "left", "h", "backspace":
			if m.dir == "" {
				return nil
			}
			if filepath.VolumeName(m.dir) != "" && filepath.Dir(m.dir) == m.dir {
				return m.readDir("")
			}
			return m.readDir(filepath.Dir(m.dir))
		case "right", "l", "enter":
			if strings.HasSuffix(choice, "/") {
				if m.dir == "" {
					return m.readDir(filepath.FromSlash(choice))
				}
				return m.readDir(filepath.Join(m.dir, choice))
			}
		case "space", ".":
			if m.dir == "" || k == "." && filepath.Dir(m.dir) == m.dir {
				m.notice = "Open a folder to select files."
				return nil
			}
			path := m.dir
			if k == "space" {
				if choice == "" {
					return nil
				}
				path = filepath.Join(m.dir, choice)
			}
			if i := slices.Index(m.selected, path); i >= 0 {
				m.selected = slices.Delete(m.selected, i, i+1)
			} else {
				m.selected = append(m.selected, path)
			}
		case "c":
			if len(m.selected) > 0 {
				m.screen = "review"
				m.scroll = 0
				return nil
			}
			m.notice = "Select an item with Space first."
		}
		return nil
	}
	if m.screen == "review" {
		switch k {
		case "up", "k":
			m.scroll = max(0, m.scroll-1)
		case "down", "j":
			m.scroll = min(max(0, len(m.reviewLines())-max(1, m.h-14)), m.scroll+1)
		case "enter", "c":
			return m.policy(true)
		}
		return nil
	}
	if m.screen == "link" {
		switch k {
		case "v":
			m.reveal = !m.reveal
			m.scroll = 0
		case "down":
			if m.reveal {
				m.scroll = min(max(0, len(m.credentials())-max(1, m.h-10)), m.scroll+1)
			}
		case "up":
			m.scroll = max(0, m.scroll-1)
		case "c", "k":
			value := m.link.Link
			if k == "k" {
				value = m.link.Key
			}
			m.notice = "Clipboard request sent. Press v if your terminal blocks OSC 52."
			return tea.SetClipboard(value)
		}
		return nil
	}
	switch k {
	case "1":
		m.back()
		return nil
	case "2":
		m.back()
		m.screen = "transfers"
		return nil
	case "3":
		m.back()
		m.screen = "daemon"
		return statusCmd
	case "n":
		if !m.online {
			m.notice = "Start the daemon first."
			return nil
		}
		m.back()
		m.screen = "pick"
		m.selected = nil
		dir, err := os.Getwd()
		if err != nil {
			dir, _ = os.UserHomeDir()
		}
		return m.readDir(dir)
	}
	if m.screen == "daemon" {
		switch k {
		case "s":
			if m.online {
				m.ask("stop", "")
			} else {
				return m.control("start")
			}
		case "a":
			if m.serviceStatus.Enabled {
				return m.control("disable")
			}
			return m.control("enable")
		case "i":
			return m.control("install")
		}
		return nil
	}
	if m.screen == "transfers" || m.screen == "inspect" {
		n := len(m.result.Transfers)
		if m.screen == "inspect" {
			n = len(m.link.Shares[0].Sources)
		}
		if k == "down" || k == "j" {
			m.scroll = min(max(0, n-1), m.scroll+1)
		}
		if k == "up" || k == "k" {
			m.scroll = max(0, m.scroll-1)
		}
		return nil
	}
	s := m.current()
	if s == nil {
		return nil
	}
	switch k {
	case "up", "k":
		m.index = max(0, m.index-1)
	case "down", "j":
		m.index = min(len(m.result.Shares)-1, m.index+1)
	case "enter":
		if !closed(*s) {
			return m.issue(share.Request{Action: "inspect", ID: s.ID})
		}
	case "l":
		return m.issue(share.Request{Action: "links", ID: s.ID})
	case "p":
		if s.State == "Paused" {
			return m.issue(share.Request{Action: "resume", ID: s.ID})
		}
		if !closed(*s) {
			m.ask("pause", s.ID)
		}
	case "e":
		if !closed(*s) && s.Expires != 0 {
			m.confirmID = s.ID
			return m.policy(false)
		}
	case "r":
		if closed(*s) {
			m.ask("remove", s.ID)
		} else {
			m.ask("revoke", s.ID)
		}
	}
	return nil
}
func closed(s share.Summary) bool {
	return s.State == "Expired" || s.State == "Revoked" || s.State == "Exhausted"
}
