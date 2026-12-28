package tui

import (
	"fmt"
	"slices"
	"testing"
)

func TestTimestampSortUsesVisibleIndexesAndSourceTies(t *testing.T) {
	m := model{items: []Item{
		{UpdatedAt: "invalid", CreatedAt: "2026-04-03T12:00:00Z"},
		{UpdatedAt: "1999-12-31T00:00:00Z"},
		{UpdatedAt: "2026-04-03T13:00:00+01:00", CreatedAt: "2020-03-06T00:00:00Z"},
		{Subtitle: "Team  person    \t2026-04-03T12:00:00.000000001Z  other"},
		{UpdatedAt: "0001-01-01T00:00:00Z"},
		{UpdatedAt: "unknown", Subtitle: "no date"},
		{},
	}}
	for _, tt := range []struct {
		mode sortMode
		want []int
	}{
		{sortNewest, []int{3, 0, 2, 4, 5, 6}},
		{sortOldest, []int{4, 0, 2, 3, 5, 6}},
	} {
		indexes := []int{6, 5, 4, 2, 3, 0}
		m.sortItemIndexes(indexes, tt.mode)
		if !slices.Equal(indexes, tt.want) {
			t.Fatalf("mode %v sorted %v, want %v", tt.mode, indexes, tt.want)
		}
	}
}

func BenchmarkTimestampSort(b *testing.B) {
	for _, source := range []string{"updated", "subtitle", "missing"} {
		for _, n := range []int{10, 1000} {
			b.Run(fmt.Sprintf("%s/%d", source, n), func(b *testing.B) {
				m := model{items: make([]Item, n)}
				indexes := make([]int, n)
				for i := range m.items {
					k := i * 7919 % n
					stamp := fmt.Sprintf("2026-04-03T12:%02d:%02dZ", k/60, k%60)
					switch source {
					case "updated":
						m.items[i].UpdatedAt = stamp
					case "subtitle":
						m.items[i].Subtitle = "Team  " + stamp
					case "missing":
						m.items[i].Subtitle = "Team  author"
					}
				}
				b.ReportAllocs()
				for b.Loop() {
					for i := range indexes {
						indexes[i] = i
					}
					m.sortItemIndexes(indexes, sortNewest)
				}
			})
		}
	}
}
