package main

import (
	"fmt"
	"testing"

	"github.com/apoindevster/TailShare/cli/internal/share"
)

func BenchmarkPickerFilter(b *testing.B)      { benchmarkFilter(b, false) }
func BenchmarkPickerFirstFilter(b *testing.B) { benchmarkFilter(b, true) }

func benchmarkFilter(b *testing.B, first bool) {
	m := newUI(share.Paths{})
	m.screen = "pick"
	files := make([]string, 10000)
	for i := range files {
		files[i] = fmt.Sprintf("Trip Photo-%05d.JPG", i)
	}
	m.Update(directory{files: files})
	b.ReportAllocs()
	for b.Loop() {
		if first {
			// Isolate the cost of building the search cache after a directory load.
			m.searchNames, m.filtered = nil, nil
		}
		m.filter.SetValue("PHOTO-09")
		m.filterChoices()
		if len(m.choices) != 1000 {
			b.Fatal("incorrect filter match count")
		}
		m.filter.Reset()
		m.filterChoices()
	}
}
