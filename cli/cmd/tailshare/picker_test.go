package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/apoindevster/TailShare/cli/internal/share"
	"github.com/charmbracelet/x/ansi"
)

func typeQuery(m *model, text string) {
	for _, r := range text {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestPickerFilter(t *testing.T) {
	m := newUI(share.Paths{})
	m.screen = "pick"
	m.dir = t.TempDir()
	items := []string{"Album/", "Quick cut.MOV", "Quick cut.txt", "other.txt"}
	m.Update(directory{path: m.dir, files: items})
	m.key("space")
	typeQuery(m, "/quick cut.")
	if !m.filter.Focused() || m.screen != "pick" || !slices.Equal(m.choices, items[1:3]) || len(m.selected) != 1 {
		t.Fatal("typed shortcuts must only edit the filter")
	}
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "2 of 4") || strings.Contains(view, "other.txt") {
		t.Fatal("incorrect visible matches")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.filter.Focused() || m.cursor != 1 || len(m.choices) != 2 {
		t.Fatal("Enter should return to the filtered list")
	}
	m.key("space")
	want := []string{filepath.Join(m.dir, "Album"), filepath.Join(m.dir, "Quick cut.txt")}
	if !slices.Equal(m.selected, want) {
		t.Fatal("wrong file selected in filtered list")
	}
	typeQuery(m, "/t")
	if len(m.choices) != 1 || m.choices[0] != "Quick cut.txt" {
		t.Fatal("slash should reopen the current query")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if m.cursor != 1 || len(m.choices) != 2 {
		t.Fatal("lost the current match while editing")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.hasFilter() || m.screen != "pick" || !slices.Equal(m.choices, items) || m.cursor != 2 || !slices.Equal(m.selected, want) {
		t.Fatal("clearing the filter should keep the current file and all selections")
	}
	typeQuery(m, "/nothing")
	if len(m.choices) != 0 || !strings.Contains(m.View().Content, "No matching files or folders.") {
		t.Fatal("missing no-results state")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.key("space")
	if !slices.Equal(m.selected, want) {
		t.Fatal("empty results changed selection")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.screen != "pick" || m.hasFilter() {
		t.Fatal("Escape should clear the applied filter first")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.screen != "shares" {
		t.Fatal("Escape should leave the unfiltered picker")
	}
}

func TestPickerFilterDirectoryChange(t *testing.T) {
	m := newUI(share.Paths{})
	m.screen = "pick"
	parent := t.TempDir()
	m.readDir(parent)
	typeQuery(m, "/")
	m.Update(tea.PasteMsg{Content: "été"})
	m.Update(directory{path: parent, files: []string{"notes", "Été/"}})
	if !slices.Equal(m.choices, []string{"Été/"}) {
		t.Fatal("late directory listing ignored the query")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.key("enter")
	if m.hasFilter() || m.dir != filepath.Join(parent, "Été") || len(m.choices) != 0 {
		t.Fatal("filter leaked into another directory")
	}
	m.Update(directory{path: parent, files: []string{"stale"}})
	if len(m.choices) != 0 {
		t.Fatal("accepted stale parent listing")
	}
	m.Update(directory{path: m.dir, files: []string{"notes"}})
	if !slices.Equal(m.choices, []string{"notes"}) {
		t.Fatal("new directory is still filtered")
	}
}

func TestPickerFilterResize(t *testing.T) {
	m := newUI(share.Paths{})
	m.screen = "pick"
	typeQuery(m, "/")
	m.Update(tea.PasteMsg{Content: strings.Repeat("写真", 60)})
	for _, width := range []int{80, 54, 69, 120} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 20})
		view := m.View().Content
		if !strings.Contains(view, "Enter") || !strings.Contains(view, "Esc") {
			t.Fatal("filter controls hidden")
		}
		for _, line := range strings.Split(view, "\n") {
			if ansi.StringWidth(line) > width {
				t.Fatalf("filter overflow at width %d", width)
			}
		}
	}
}

func TestPickerUnicodeAndRefresh(t *testing.T) {
	m := newUI(share.Paths{})
	m.screen = "pick"
	m.dir = t.TempDir()
	m.Update(directory{path: m.dir, files: []string{"Cafe\u0301.txt", "Tea.jpg"}})
	typeQuery(m, "/CAFÉ")
	if !slices.Equal(m.choices, []string{"Cafe\u0301.txt"}) {
		t.Fatal("filter failed to match a decomposed name")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.key("space")
	if !slices.Equal(m.selected, []string{filepath.Join(m.dir, "Cafe\u0301.txt")}) {
		t.Fatal("changed the original filename")
	}
	m.Update(directory{path: m.dir, files: []string{"Other.txt", "Café.jpg"}})
	if !slices.Equal(m.choices, []string{"Café.jpg"}) {
		t.Fatal("stale names after a directory refresh")
	}
}
