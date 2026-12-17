package vector

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"testing"
)

func TestTopKMatchesStableSort(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	scores := []float64{math.Inf(-1), math.NaN(), math.Inf(1), 0, math.Copysign(0, -1), 1, 2, 3}
	for _, n := range []int{0, 1, 2, 3, 8, 31, 128, 1025} {
		items := make([]Scored[int], n)
		for i := range items {
			items[i] = Scored[int]{Item: i, Score: scores[rng.IntN(len(scores))]}
		}
		original := slices.Clone(items)
		for _, less := range []func(int, int) bool{nil, func(a, b int) bool { return a%5 < b%5 }, func(a, b int) bool { return a > b }} {
			want := slices.Clone(original)
			sort.SliceStable(want, func(i, j int) bool {
				if order := cmp.Compare(want[i].Score, want[j].Score); order != 0 {
					return order > 0
				}
				return less != nil && less(want[i].Item, want[j].Item)
			})
			for _, limit := range []int{-1, 0, 1, 2, 3, 7, 20, n / 2, n - 1, n, math.MaxInt} {
				got := TopK(items, limit, less)
				size := min(max(0, limit), n)
				if len(got) != size || (size == 0 && got != nil) {
					t.Fatalf("n=%d k=%d got %v", n, limit, got)
				}
				for j, row := range got {
					if row.Item != want[j].Item || math.Float64bits(row.Score) != math.Float64bits(want[j].Score) {
						t.Fatalf("n=%d k=%d row %d = %v, want %v", n, limit, j, row, want[j])
					}
				}
				if size > 0 {
					got[0].Item = -1
				}
				for j, row := range items {
					if row.Item != original[j].Item || math.Float64bits(row.Score) != math.Float64bits(original[j].Score) {
						t.Fatalf("input changed at %d", j)
					}
				}
			}
		}
	}
}

func BenchmarkTopK(b *testing.B) {
	for _, n := range []int{1000, 100000} {
		rng := rand.New(rand.NewPCG(1, 2))
		items := make([]Scored[int], n)
		for i := range items {
			items[i] = Scored[int]{Item: i, Score: rng.Float64()}
		}
		for _, k := range []int{20, n} {
			b.Run(fmt.Sprintf("n=%d/k=%d", n, k), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					TopK(items, k, nil)
				}
			})
		}
	}
}
