package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/moby/moby/api/types/build"
)

func TestCacheToRemove(t *testing.T) {
	now := time.Now()
	rec := func(id string, size int64, days int, shared bool, parents ...string) build.CacheRecord {
		used := now.Add(-time.Duration(days) * 24 * time.Hour)
		return build.CacheRecord{ID: id, Size: size, LastUsedAt: &used, Shared: shared, Parents: parents, Description: "mount / from exec"}
	}
	base := rec("base", 1000, 30, true)
	base.Description = "pulled from docker.io/library/node:22"
	busy := rec("busy", 100, 30, false)
	busy.InUse = true
	for name, c := range map[string]struct {
		cache []build.CacheRecord
		old   bool // the older image store
		drop  map[string]bool
		limit int64
		want  []string
		freed int64
	}{
		"old goes, children first":              {cache: []build.CacheRecord{rec("a", 10, 9, false), rec("b", 5, 8, false, "a")}, limit: 100, want: []string{"b", "a"}, freed: 15},
		"old stays under newer":                 {cache: []build.CacheRecord{rec("a", 10, 9, false), rec("b", 5, 1, false, "a")}, limit: 100},
		"in use stays":                          {cache: []build.CacheRecord{busy}, limit: 1},
		"an image's is never too old":           {cache: []build.CacheRecord{rec("a", 10, 30, true)}, limit: 100},
		"an image's counts for the limit":       {cache: []build.CacheRecord{rec("a", 60, 3, true), rec("b", 60, 1, true)}, limit: 100, want: []string{"a"}, freed: 30},
		"except in the older store":             {cache: []build.CacheRecord{rec("a", 60, 3, true), rec("b", 60, 1, true)}, old: true, limit: 100},
		"a downloaded layer is the image's own": {cache: []build.CacheRecord{base, rec("a", 60, 1, true, "base")}, limit: 100},
		"the longest unused end of a chain":     {cache: []build.CacheRecord{rec("a", 50, 5, false), rec("b", 50, 1, false, "a"), rec("c", 50, 3, false)}, limit: 100, want: []string{"c"}, freed: 50},
		"of removed images":                     {cache: []build.CacheRecord{rec("a", 10, 0, false), rec("b", 10, 0, false)}, drop: map[string]bool{"a": true}, limit: 100, want: []string{"a"}, freed: 10},
		"an empty one is not in the way":        {cache: []build.CacheRecord{rec("a", 200, 2, false), rec("b", 0, 1, false, "a")}, limit: 100, want: []string{"b", "a"}, freed: 200},
	} {
		ids, freed := cacheToRemove(c.cache, !c.old, c.drop, c.limit, now)
		if !slices.Equal(ids, c.want) || freed != c.freed {
			t.Errorf("%s: %v, %d; want %v, %d", name, ids, freed, c.want, c.freed)
		}
	}
}
