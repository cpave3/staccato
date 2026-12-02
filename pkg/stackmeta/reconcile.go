package stackmeta

import (
	"fmt"
	"maps"
	"slices"

	"github.com/cpave3/staccato/pkg/graph"
)

// Report is what Reconcile found and did.
type Report struct {
	// Changed: the graph was changed and has to be stored.
	Changed bool
	// Notices are for the user: changes that were not applied, and why.
	Notices []string
	// Gone are branches whose metadata was deleted on origin while this clone
	// still has the branch: merged, deleted or detached in another clone. They
	// stay in the graph.
	Gone []string
}

// pending is metadata waiting to be put into the graph.
type pending struct {
	oid     string
	entry   Entry
	fetched bool
}

// Reconcile brings g, the local metadata and origin's fetched metadata
// together. A branch of g without metadata is given some. Origin's metadata is
// taken for every branch this clone has not edited since the two last agreed;
// for the others the local edit stays, and one that origin contradicts is
// reported. It touches no branch.
func (s *Store) Reconcile(g *graph.Graph) (*Report, error) {
	if !s.enabled {
		return &Report{}, nil
	}
	r, err := s.readRefs()
	if err != nil {
		return nil, err
	}
	synced, err := s.loadSynced()
	if err != nil {
		return nil, err
	}
	syncedBefore := maps.Clone(synced)
	report := &Report{}
	changes, err := s.resume(g, r, synced)
	if err != nil {
		return nil, err
	}
	setLocal := func(name, oid string) {
		r.local[name] = oid
		changes[name] = oid
		if oid == "" {
			delete(r.local, name)
		}
	}
	setMeta := func(name, oid string) {
		a := synced[name]
		a.Meta = oid
		synced[name] = a
	}

	// Only the graph file tells of an earlier st: a shared graph may be the one
	// of another machine, and a file that is missing or unreadable says nothing.
	var file *graph.Graph
	if s.graphFile != "" {
		if f, err := graph.LoadGraph(s.graphFile); err == nil {
			file = f
		}
	}
	onFile := file != nil
	for _, name := range slices.Sorted(maps.Keys(r.local)) {
		if _, in := g.Branches[name]; in || !onFile || !synced[name].Stacked || synced[name].Pending != "" {
			continue
		}
		if _, in := file.Branches[name]; in {
			continue
		}
		if r.fetched[name] != "" {
			report.Notices = append(report.Notices, fmt.Sprintf("'%s' was taken out of its stack by an earlier st; 'st sync' will take it out on origin too", name))
			if a := synced[name]; a.Meta == "" {
				a.Meta = r.fetched[name]
				synced[name] = a
			}
		}
		setLocal(name, "")
	}
	for name := range synced {
		if _, in := g.Branches[name]; !in || !onFile {
			a := synced[name]
			a.Stacked = false
			synced[name] = a
		}
	}
	var stacked []string
	if onFile {
		stacked = slices.Sorted(maps.Keys(g.Branches))
	}

	// The graph of an earlier st, or of an import, has no metadata yet.
	for _, name := range slices.Sorted(maps.Keys(g.Branches)) {
		if r.local[name] != "" || r.branchless(name) {
			continue
		}
		oid, err := s.hash(g.Branches[name], g.Root)
		if err != nil {
			return nil, err
		}
		setLocal(name, oid)
	}

	entries, unreadable, err := s.readEntries(r)
	if err != nil {
		return nil, err
	}

	// The graph and the metadata are saved together, so a parent they disagree
	// on was set by an earlier st, or by one that could not write the metadata.
	for _, name := range slices.Sorted(maps.Keys(g.Branches)) {
		b := g.Branches[name]
		e, ok := entries[r.local[name]]
		if !ok || e.Parent == b.Parent {
			continue
		}
		oid, err := s.hash(b, g.Root)
		if err != nil {
			return nil, err
		}
		if a := synced[name]; behindOrigin(r.local[name], r.fetched[name], a) && leftStack(e.Parent, g) {
			// Its parent left the stack: no decision about this one.
			a.Meta = oid
			synced[name] = a
		}
		setLocal(name, oid)
		entries[oid] = Entry{Format: Format, Parent: b.Parent, Base: b.BaseSHA, Trunk: g.Root}
	}

	names := map[string]bool{}
	for _, m := range []map[string]string{r.local, r.fetched} {
		for name := range m {
			names[name] = true
		}
	}
	for name := range synced {
		names[name] = true
	}

	todo := map[string]pending{}
	var gone []string
	for _, name := range slices.Sorted(maps.Keys(names)) {
		local, fetched, base := r.local[name], r.fetched[name], synced[name].Meta
		_, inGraph := g.Branches[name]
		// want puts metadata in the graph if it can be read.
		want := func(oid string, isFetched bool) {
			if reason, bad := unreadable[oid]; bad {
				if isFetched {
					report.Notices = append(report.Notices, fmt.Sprintf("the stack metadata of '%s' on origin %s; it was not applied", name, reason))
				}
				return
			}
			todo[name] = pending{oid, entries[oid], isFetched}
		}
		switch {
		case local == fetched && local == "":
			// Remembered, should another clone put it back.
			detached := synced[name].Detached && !inGraph && r.tip(name) != ""
			delete(synced, name)
			if detached {
				synced[name] = agreed{Detached: true}
			}
		case local == fetched:
			setMeta(name, local)
			if !inGraph {
				want(local, false)
			}
		case fetched == "" && base != "" && local == base:
			if r.heads[name] == "" {
				gone = append(gone, name)
			} else {
				report.Gone = append(report.Gone, name)
				if !inGraph {
					want(local, false)
				}
			}
		case fetched == "":
			// Not on origin yet, or edited here since origin dropped it.
			setMeta(name, "")
			if !inGraph {
				want(local, false)
			}
		case local == "" && base == "":
			want(fetched, true)
		case local == "":
			if fetched != base {
				report.Notices = append(report.Notices, fmt.Sprintf("'%s' was taken out of its stack here, but changed on origin; 'st sync' will remove it there", name))
			}
		case fetched == base:
			// An edit made here that is not pushed yet.
			if !inGraph {
				want(local, false)
			}
		case local == base:
			want(fetched, true)
		default:
			mine, theirs := entries[local], entries[fetched]
			_, badMine := unreadable[local]
			_, badTheirs := unreadable[fetched]
			switch {
			case badTheirs:
				want(fetched, true)
			case badMine:
				// Nothing to compare: what is here stays.
			case base != "" && synced[name].Parent == mine.Parent && mine.Parent != theirs.Parent:
				// Only restacked here, but moved there.
				want(fetched, true)
			case mine.Parent == theirs.Parent && mine.Trunk == theirs.Trunk:
				// The same stack, restacked on both sides. Origin's base goes
				// with origin's commits.
				if r.heads[name] == "" || r.heads[name] == r.tracking[name] {
					want(fetched, true)
				}
			default:
				report.Notices = append(report.Notices, fmt.Sprintf(
					"'%s' was stacked on '%s' here and on '%s' on origin: keeping yours, which 'st sync' will push (to take origin's: st move --onto %s)",
					name, mine.Parent, theirs.Parent, theirs.Parent))
			}
		}
	}

	applied, moved := s.apply(g, todo)
	for _, name := range slices.Sorted(maps.Keys(todo)) {
		p := todo[name]
		if b, ok := g.Branches[name]; p.fetched && r.heads[name] != "" && (!ok || b.Parent != p.entry.Parent) && leftStack(p.entry.Parent, g) {
			report.Notices = append(report.Notices, fmt.Sprintf("'%s' was not moved onto '%s', where origin has it: '%s' is in no stack here", name, p.entry.Parent, p.entry.Parent))
		}
	}
	for _, name := range applied {
		p := todo[name]
		if r.local[name] != p.oid {
			setLocal(name, p.oid)
		}
		if p.fetched {
			setMeta(name, p.oid)
		}
		report.Changed = report.Changed || moved[name]
		if a := synced[name]; a.Detached && p.fetched {
			report.Notices = append(report.Notices, fmt.Sprintf("'%s' is back in the stack, on '%s': it was taken out here, and another clone has published it again (to take it out: st detach %s)", name, p.entry.Parent, name))
		}
	}

	for _, name := range gone {
		b, ok := g.Branches[name]
		if ok {
			children := g.GetChildren(name)
			g.ReparentChildren(name, b.Parent)
			g.RemoveBranch(name)
			for _, child := range children {
				oid, err := s.hash(child, g.Root)
				if err != nil {
					return nil, err
				}
				setLocal(child.Name, oid)
			}
			report.Changed = true
		}
		setLocal(name, "")
		delete(synced, name)
	}

	fresh := map[string]bool{}
	for _, name := range applied {
		fresh[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(g.Branches)) {
		if s.settle(g, name, r, entries, fresh[name]) {
			report.Changed = true
		}
		if tip := r.heads[name]; tip != "" && tip == r.tracking[name] {
			a := synced[name]
			a.Head = tip
			synced[name] = a
		}
	}

	for _, name := range stacked {
		a := synced[name]
		a.Stacked = true
		synced[name] = a
	}
	for name, a := range synced {
		if _, in := g.Branches[name]; in {
			a.Detached = false
		}
		if e, ok := entries[a.Meta]; ok {
			a.Parent = e.Parent
		} else if a.Meta == "" {
			a.Parent = ""
		}
		synced[name] = a
	}

	report.Notices = append(report.Notices, s.writeLocal(changes, synced)...)
	if !maps.Equal(synced, syncedBefore) {
		if err := s.saveSynced(synced); err != nil {
			return nil, err
		}
	}
	return report, nil
}

// readEntries decodes every metadata blob. The second map says why a blob
// could not be read.
func (s *Store) readEntries(r refs) (map[string]Entry, map[string]string, error) {
	oids := map[string]bool{}
	for _, m := range []map[string]string{r.local, r.fetched} {
		for _, oid := range m {
			oids[oid] = true
		}
	}
	blobs, err := s.readBlobs(slices.Sorted(maps.Keys(oids)))
	if err != nil {
		return nil, nil, err
	}
	entries, unreadable := map[string]Entry{}, map[string]string{}
	for oid := range oids {
		data, ok := blobs[oid]
		if !ok {
			unreadable[oid] = "is not a metadata document"
			continue
		}
		e, err := decode(data)
		if err != nil {
			unreadable[oid] = err.Error()
			continue
		}
		entries[oid] = e
	}
	return entries, unreadable, nil
}

// apply puts the pending metadata into g, parents before children, leaving
// out what has no parent in g, would make a cycle, or is a stack on another
// trunk. It returns the branches applied and those whose place changed.
func (s *Store) apply(g *graph.Graph, todo map[string]pending) ([]string, map[string]bool) {
	var applied []string
	moved := map[string]bool{}
	done := map[string]bool{}
	for progress := true; progress; {
		progress = false
		for _, name := range slices.Sorted(maps.Keys(todo)) {
			if done[name] || name == g.Root {
				continue
			}
			e := todo[name].entry
			if _, stacked := g.Branches[e.Trunk]; e.Trunk != g.Root && !stacked {
				continue
			}
			if _, ok := g.Branches[e.Parent]; e.Parent != g.Root && !ok {
				continue
			}
			if g.ValidateNoCycle(name, e.Parent) != nil {
				continue
			}
			b, ok := g.Branches[name]
			if !ok {
				g.AddBranch(name, e.Parent, e.Base, "")
				moved[name] = true
			} else if b.Parent != e.Parent {
				b.Parent = e.Parent
				moved[name] = true
			}
			done[name], progress = true, true
			applied = append(applied, name)
		}
	}
	return applied, moved
}

// settle makes the graph's base and head for a branch fit the commits this
// clone has. Metadata can arrive before the commits it describes: until the
// branch catches up, the graph keeps a base that is in the branch. It reports
// whether the graph changed.
func (s *Store) settle(g *graph.Graph, name string, r refs, entries map[string]Entry, fresh bool) bool {
	b := g.Branches[name]
	before := *b
	e, ok := entries[r.local[name]]
	head := r.heads[name]
	if fresh || b.HeadSHA == "" {
		b.HeadSHA = r.tip(name)
	}
	if ok && b.BaseSHA != e.Base {
		switch {
		case head == "":
			b.BaseSHA = e.Base
		case s.contains(head, e.Base):
			if fresh || s.contains(e.Base, b.BaseSHA) || !s.contains(head, b.BaseSHA) {
				b.BaseSHA = e.Base
			}
		case fresh && !s.contains(head, b.BaseSHA):
			if base, err := s.git.GetMergeBase(head, e.Base); err == nil {
				b.BaseSHA = base
			}
		}
	} else if ok && fresh && head != "" && !s.contains(head, b.BaseSHA) {
		if base, err := s.git.GetMergeBase(head, b.BaseSHA); err == nil {
			b.BaseSHA = base
		}
	}
	return *b != before
}

// contains reports whether commit has ancestor in its history.
func (s *Store) contains(commit, ancestor string) bool {
	ok, err := s.git.IsAncestor(ancestor, commit)
	return err == nil && ok
}
