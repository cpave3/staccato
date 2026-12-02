package stackmeta

import (
	"maps"
	"slices"
)

// Trunk picks the root of a clone that has no graph yet: current, unless the
// stacks on origin stand on another branch and none on current.
func (s *Store) Trunk(current string) (string, error) {
	if !s.enabled {
		return current, nil
	}
	r, err := s.readRefs()
	if err != nil {
		return "", err
	}
	entries, _, err := s.readEntries(r)
	if err != nil {
		return "", err
	}
	count := map[string]int{}
	for _, m := range []map[string]string{r.local, r.fetched} {
		for _, oid := range m {
			if e, ok := entries[oid]; ok {
				count[e.Trunk]++
			}
		}
	}
	best := current
	for _, trunk := range slices.Sorted(maps.Keys(count)) {
		if count[current] == 0 && count[trunk] > count[best] {
			best = trunk
		}
	}
	return best, nil
}
