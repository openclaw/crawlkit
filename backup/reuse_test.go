package backup

import (
	"context"
	"strings"
	"testing"
)

func TestShardAssignmentMaximizesHealthyReuse(t *testing.T) {
	hash := strings.Repeat("a", 64)
	base := "data/items.age"
	child := versionedShardPath(base, hash)
	grandchild := versionedShardPath(child, hash)
	sibling := strings.TrimSuffix(child, ".age") + "-" + strings.Repeat("b", 32) + ".age"
	prior := Manifest{Shards: []ShardEntry{
		{Table: "a", Path: base, SHA256: hash}, {Table: "a", Path: child, SHA256: hash},
		{Table: "a", Path: grandchild, SHA256: hash}, {Table: "b", Path: sibling, SHA256: hash},
	}}
	type choice struct {
		table, path string
		eligible    int
	}
	choices := []choice{{"a", base, 0b0011}, {"b", base, 0b1001}, {"a", child, 0b0110},
		{"b", child, 0b0010}, {"a", grandchild, 0b0100}}
	bit := map[string]int{base: 1, child: 2, grandchild: 4, sibling: 8}
	var best func([]choice, int) int
	best = func(requests []choice, free int) int {
		if len(requests) == 0 {
			return 0
		}
		maximum := best(requests[1:], free)
		for candidates := requests[0].eligible & free; candidates != 0; candidates &= candidates - 1 {
			object := candidates & -candidates
			maximum = max(maximum, 1+best(requests[1:], free&^object))
		}
		return maximum
	}
	var sequence [4]choice
	for code := 0; code < 625; code++ {
		next := code
		for i := range sequence {
			sequence[i] = choices[next%len(choices)]
			next /= len(choices)
		}
		for healthy := 0; healthy < 16; healthy++ {
			pool := newShardReuse()
			checked := map[shardCheck]bool{}
			pool.verify = func(_ context.Context, _ Config, key shardCheck) (int64, bool, error) {
				if checked[key] {
					t.Fatalf("requests %v, healthy %04b: verified %s twice", sequence, healthy, key.path)
				}
				checked[key] = true
				return 17, bit[key.path]&healthy != 0, nil
			}
			used := map[*shardAssignment]int{}
			for i, req := range sequence {
				free := healthy & req.eligible
				for previous := range used {
					free &^= bit[previous.entry.Path]
				}
				selection := &shardAssignment{request: shardRequest{req.table, req.path, hash, 2}, entry: ShardEntry{Rows: 1}}
				ok, err := pool.assign(t.Context(), Config{}, prior, selection, map[string]bool{})
				if err != nil {
					t.Fatal(err)
				}
				if free != 0 && (!ok || free&bit[selection.entry.Path] == 0) {
					t.Fatalf("request %v, free %04b: selected %q (ok=%t)", req, free, selection.entry.Path, ok)
				}
				if i == 0 && req.path == base && healthy&bit[base] != 0 {
					want := base
					if req.table == "b" && healthy&bit[sibling] != 0 {
						want = sibling
					}
					if !ok || selection.entry.Path != want {
						t.Fatalf("table %s, healthy %04b: first path %q (ok=%t), want %q", req.table, healthy, selection.entry.Path, ok, want)
					}
				}
				if ok {
					used[selection] = i
				}
			}
			if len(used) != best(sequence[:], healthy) || len(pool.assigned) != len(used) {
				t.Fatalf("requests %v, healthy %04b: assigned %d", sequence, healthy, len(used))
			}
			seen := 0
			for selection, i := range used {
				object := bit[selection.entry.Path]
				if object&sequence[i].eligible&healthy == 0 || seen&object != 0 || pool.assigned[selection.entry.Path] != selection {
					t.Fatalf("requests %v, healthy %04b: conflicting assignment %+v", sequence, healthy, selection.entry)
				}
				seen |= object
			}
		}
	}
}
