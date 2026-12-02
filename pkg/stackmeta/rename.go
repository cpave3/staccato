package stackmeta

import (
	"maps"
	"slices"

	"github.com/cpave3/staccato/pkg/graph"
)

// Rename is a branch that another clone renamed and this one still has under
// its earlier name.
type Rename struct {
	From, To string
	// ToLocal is set when there is a local branch of the new name as well.
	ToLocal bool
	// Edited is set when From has commits that origin was not given as From.
	Edited bool
}

// Renames returns the branches of g that this clone has under a name that
// another clone gave up for another one.
func (s *Store) Renames(g *graph.Graph) ([]Rename, error) {
	if !s.enabled {
		return nil, nil
	}
	r, err := s.readRefs()
	if err != nil {
		return nil, err
	}
	synced, err := s.loadSynced()
	if err != nil {
		return nil, err
	}
	var renames []Rename
	for _, from := range slices.Sorted(maps.Keys(g.Branches)) {
		if to := g.Renamed[from]; renamedElsewhere(g, from, to, r, synced[from]) {
			renames = append(renames, Rename{From: from, To: to, ToLocal: r.heads[to] != "", Edited: r.heads[from] != synced[from].Head})
		}
	}
	return renames, nil
}

// renamedElsewhere reports that this clone's branch from is the one that another
// clone renamed to to, and that it can take its place.
func renamedElsewhere(g *graph.Graph, from, to string, r refs, a agreed) bool {
	if _, in := g.Branches[to]; !in || g.ValidateNoCycle(from, to) != nil {
		return false
	}
	// A branch of the same name that never was origin's is another one.
	known := a.Head != "" || a.Meta != ""
	return known && r.heads[from] != "" && r.fetched[from] == ""
}

// MoveAgreed takes the commit on which this clone and origin last agreed for
// from over to to, as which the git branch goes on, so that it is judged by
// it. It reports whether another clone has published other commits since.
func (s *Store) MoveAgreed(from, to string) (changedThere bool, err error) {
	if !s.enabled {
		return false, nil
	}
	r, err := s.readRefs()
	if err != nil {
		return false, err
	}
	synced, err := s.loadSynced()
	if err != nil {
		return false, err
	}
	a := synced[to]
	a.Head = synced[from].Head
	synced[to] = a
	return r.tracking[to] != a.Head, s.saveSynced(synced)
}

// readRenames records in g the earlier names that the local metadata gives its
// branches: another clone's, once applied, and what an earlier st left out of
// the graph file.
func readRenames(g *graph.Graph, r refs, entries map[string]Entry, report *Report) {
	before := maps.Clone(g.Renamed)
	for _, name := range slices.Sorted(maps.Keys(g.Branches)) {
		if e, ok := entries[r.local[name]]; ok {
			g.SetRenamedFrom(name, e.RenamedFrom)
		}
	}
	report.Changed = report.Changed || !maps.Equal(before, g.Renamed)
}
