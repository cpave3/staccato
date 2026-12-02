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
	changes, err := s.resume(g, r, synced)
	if err != nil {
		return nil, err
	}
	c := &reconciliation{s: s, g: g, r: r, synced: synced, changes: changes, report: &Report{}, todo: map[string]pending{}}

	stacked := c.dropEarlierRemovals()
	if err := c.addMissing(); err != nil {
		return nil, err
	}
	if c.entries, c.unreadable, err = s.readEntries(r); err != nil {
		return nil, err
	}
	if err := c.takeGraphParents(); err != nil {
		return nil, err
	}
	for _, name := range c.names() {
		c.decide(name)
	}
	applied := c.applyPending()
	if err := c.removeGone(); err != nil {
		return nil, err
	}
	c.settleAll(applied)
	c.updateAgreed(stacked)

	c.report.Notices = append(c.report.Notices, s.writeLocal(changes, synced)...)
	if !maps.Equal(synced, syncedBefore) {
		if err := s.saveSynced(synced); err != nil {
			return nil, err
		}
	}
	return c.report, nil
}

// reconciliation is one run of Reconcile: the refs it read, the records of
// what was last agreed that it updates, the metadata it writes and the report.
type reconciliation struct {
	s      *Store
	g      *graph.Graph
	r      refs
	synced map[string]agreed
	// changes is the local metadata to write: branch to blob, "" to delete.
	changes map[string]string
	report  *Report

	entries    map[string]Entry
	unreadable map[string]string // blob to why it cannot be read

	// todo is the metadata to put into the graph, gone the branches to take out
	// of it.
	todo map[string]pending
	gone []string
}

// setLocal sets a branch's local metadata, "" to delete it.
func (c *reconciliation) setLocal(name, oid string) {
	c.r.local[name] = oid
	c.changes[name] = oid
	if oid == "" {
		delete(c.r.local, name)
	}
}

// setMeta sets the metadata last agreed with origin for a branch.
func (c *reconciliation) setMeta(name, oid string) {
	a := c.synced[name]
	a.Meta = oid
	c.synced[name] = a
}

func (c *reconciliation) notice(format string, args ...any) {
	c.report.Notices = append(c.report.Notices, fmt.Sprintf(format, args...))
}

// dropEarlierRemovals deletes the metadata of branches an earlier st took out
// of the graph file, which it did without touching the metadata. It returns
// the branches stacked now, for updateAgreed.
//
// Only the graph file tells of an earlier st: a shared graph may be the one of
// another machine, and a file that is missing or unreadable says nothing.
func (c *reconciliation) dropEarlierRemovals() []string {
	var file *graph.Graph
	if c.s.graphFile != "" {
		if f, err := graph.LoadGraph(c.s.graphFile); err == nil {
			file = f
		}
	}
	if file != nil {
		for _, name := range slices.Sorted(maps.Keys(c.r.local)) {
			if c.removedByEarlierSt(name, file) {
				c.dropRemoved(name)
			}
		}
	}
	// Read above, so cleared only now.
	for name := range c.synced {
		if _, in := c.g.Branches[name]; !in || file == nil {
			a := c.synced[name]
			a.Stacked = false
			c.synced[name] = a
		}
	}
	if file == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(c.g.Branches))
}

// removedByEarlierSt reports whether a branch that was stacked, with nothing
// waiting to be written, is missing from both the graph and the file.
func (c *reconciliation) removedByEarlierSt(name string, file *graph.Graph) bool {
	if _, in := c.g.Branches[name]; in {
		return false
	}
	if a := c.synced[name]; !a.Stacked || a.Pending != "" {
		return false
	}
	_, inFile := file.Branches[name]
	return !inFile
}

// dropRemoved deletes the local metadata of a branch an earlier st took out
// of its stack. Origin's stays until the next sync removes it there.
func (c *reconciliation) dropRemoved(name string) {
	if fetched := c.r.fetched[name]; fetched != "" {
		c.notice("'%s' was taken out of its stack by an earlier st; 'st sync' will take it out on origin too", name)
		if c.synced[name].Meta == "" {
			c.setMeta(name, fetched)
		}
	}
	c.setLocal(name, "")
}

// addMissing gives metadata to the branches of the graph that have none: the
// graph of an earlier st, or of an import.
func (c *reconciliation) addMissing() error {
	for _, name := range slices.Sorted(maps.Keys(c.g.Branches)) {
		if c.r.local[name] != "" || c.r.branchless(name) {
			continue
		}
		oid, err := c.s.hash(c.g.Branches[name], c.g.Root)
		if err != nil {
			return err
		}
		c.setLocal(name, oid)
	}
	return nil
}

// takeGraphParents rewrites the metadata whose parent the graph disagrees
// with. The graph and the metadata are saved together, so such a parent was
// set by an earlier st, or by one that could not write the metadata.
func (c *reconciliation) takeGraphParents() error {
	for _, name := range slices.Sorted(maps.Keys(c.g.Branches)) {
		b := c.g.Branches[name]
		e, ok := c.entries[c.r.local[name]]
		if !ok || e.Parent == b.Parent {
			continue
		}
		oid, err := c.s.hash(b, c.g.Root)
		if err != nil {
			return err
		}
		if behindOrigin(c.r.local[name], c.r.fetched[name], c.synced[name]) && leftStack(e.Parent, c.g) {
			// Its parent left the stack: no decision about this one.
			c.setMeta(name, oid)
		}
		c.setLocal(name, oid)
		c.entries[oid] = Entry{Format: Format, Parent: b.Parent, Base: b.BaseSHA, Trunk: c.g.Root}
	}
	return nil
}

// names returns every branch with local, fetched or agreed metadata.
func (c *reconciliation) names() []string {
	names := map[string]bool{}
	for _, m := range []map[string]string{c.r.local, c.r.fetched} {
		for name := range m {
			names[name] = true
		}
	}
	for name := range c.synced {
		names[name] = true
	}
	return slices.Sorted(maps.Keys(names))
}

// want puts metadata into the graph if it can be read.
func (c *reconciliation) want(name, oid string, fetched bool) {
	if reason, bad := c.unreadable[oid]; bad {
		if fetched {
			c.notice("the stack metadata of '%s' on origin %s; it was not applied", name, reason)
		}
		return
	}
	c.todo[name] = pending{oid, c.entries[oid], fetched}
}

// keep puts a branch's local metadata into the graph when the branch is not
// in it.
func (c *reconciliation) keep(name string) {
	if _, inGraph := c.g.Branches[name]; !inGraph {
		c.want(name, c.r.local[name], false)
	}
}

// decide compares a branch's local metadata with origin's and with what the
// two last agreed on, and decides which goes into the graph.
func (c *reconciliation) decide(name string) {
	local, fetched, base := c.r.local[name], c.r.fetched[name], c.synced[name].Meta
	switch {
	case local == fetched && local == "":
		c.forget(name)
	case local == fetched:
		c.setMeta(name, local)
		c.keep(name)
	case fetched == "" && base != "" && local == base:
		c.droppedOnOrigin(name)
	case fetched == "":
		// Not on origin yet, or edited here since origin dropped it.
		c.setMeta(name, "")
		c.keep(name)
	case local == "" && base == "":
		c.want(name, fetched, true)
	case local == "":
		if fetched != base {
			c.notice("'%s' was taken out of its stack here, but changed on origin; 'st sync' will remove it there", name)
		}
	case fetched == base:
		// An edit made here that is not pushed yet.
		c.keep(name)
	case local == base:
		c.want(name, fetched, true)
	default:
		c.decideEditedOnBoth(name, local, fetched, base)
	}
}

// forget drops the agreed record of a branch with no metadata on either side.
// A detached branch is remembered, should another clone put it back.
func (c *reconciliation) forget(name string) {
	_, inGraph := c.g.Branches[name]
	detached := c.synced[name].Detached && !inGraph && c.r.tip(name) != ""
	delete(c.synced, name)
	if detached {
		c.synced[name] = agreed{Detached: true}
	}
}

// droppedOnOrigin handles a branch whose metadata origin deleted and this
// clone did not edit: one this clone does not have either leaves the graph.
func (c *reconciliation) droppedOnOrigin(name string) {
	if c.r.heads[name] == "" {
		c.gone = append(c.gone, name)
		return
	}
	c.report.Gone = append(c.report.Gone, name)
	c.keep(name)
}

// decideEditedOnBoth decides for a branch whose metadata was edited here and
// on origin since they last agreed.
func (c *reconciliation) decideEditedOnBoth(name, local, fetched, base string) {
	mine, theirs := c.entries[local], c.entries[fetched]
	_, badMine := c.unreadable[local]
	_, badTheirs := c.unreadable[fetched]
	switch {
	case badTheirs:
		c.want(name, fetched, true)
	case badMine:
		// Nothing to compare: what is here stays.
	case base != "" && c.synced[name].Parent == mine.Parent && mine.Parent != theirs.Parent:
		// Only restacked here, but moved there.
		c.want(name, fetched, true)
	case mine.Parent == theirs.Parent && mine.Trunk == theirs.Trunk:
		// The same stack, restacked on both sides. Origin's base goes with
		// origin's commits.
		if c.r.heads[name] == "" || c.r.heads[name] == c.r.tracking[name] {
			c.want(name, fetched, true)
		}
	default:
		c.notice("'%s' was stacked on '%s' here and on '%s' on origin: keeping yours, which 'st sync' will push (to take origin's: st move --onto %s)",
			name, mine.Parent, theirs.Parent, theirs.Parent)
	}
}

// applyPending puts the wanted metadata into the graph and returns the
// branches it applied.
func (c *reconciliation) applyPending() []string {
	applied, moved := c.s.apply(c.g, c.todo)
	for _, name := range slices.Sorted(maps.Keys(c.todo)) {
		p := c.todo[name]
		if b, ok := c.g.Branches[name]; p.fetched && c.r.heads[name] != "" && (!ok || b.Parent != p.entry.Parent) && leftStack(p.entry.Parent, c.g) {
			c.notice("'%s' was not moved onto '%s', where origin has it: '%s' is in no stack here", name, p.entry.Parent, p.entry.Parent)
		}
	}
	for _, name := range applied {
		p := c.todo[name]
		if c.r.local[name] != p.oid {
			c.setLocal(name, p.oid)
		}
		if p.fetched {
			c.setMeta(name, p.oid)
		}
		c.report.Changed = c.report.Changed || moved[name]
		if c.synced[name].Detached && p.fetched {
			c.notice("'%s' is back in the stack, on '%s': it was taken out here, and another clone has published it again (to take it out: st detach %s)", name, p.entry.Parent, name)
		}
	}
	return applied
}

// removeGone takes the gone branches out of the graph, moving their children
// onto their parents, and forgets their metadata.
func (c *reconciliation) removeGone() error {
	for _, name := range c.gone {
		if b, ok := c.g.Branches[name]; ok {
			children := c.g.GetChildren(name)
			c.g.ReparentChildren(name, b.Parent)
			c.g.RemoveBranch(name)
			for _, child := range children {
				oid, err := c.s.hash(child, c.g.Root)
				if err != nil {
					return err
				}
				c.setLocal(child.Name, oid)
			}
			c.report.Changed = true
		}
		c.setLocal(name, "")
		delete(c.synced, name)
	}
	return nil
}

// settleAll fits every branch's base and head to the commits here, and records
// the heads that origin has too.
func (c *reconciliation) settleAll(applied []string) {
	fresh := map[string]bool{}
	for _, name := range applied {
		fresh[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(c.g.Branches)) {
		if c.s.settle(c.g, name, c.r, c.entries, fresh[name]) {
			c.report.Changed = true
		}
		if tip := c.r.heads[name]; tip != "" && tip == c.r.tracking[name] {
			a := c.synced[name]
			a.Head = tip
			c.synced[name] = a
		}
	}
}

// updateAgreed marks the stacked branches, and brings each record's parent in
// line with its metadata.
func (c *reconciliation) updateAgreed(stacked []string) {
	for _, name := range stacked {
		a := c.synced[name]
		a.Stacked = true
		c.synced[name] = a
	}
	for name, a := range c.synced {
		if _, in := c.g.Branches[name]; in {
			a.Detached = false
		}
		if e, ok := c.entries[a.Meta]; ok {
			a.Parent = e.Parent
		} else if a.Meta == "" {
			a.Parent = ""
		}
		c.synced[name] = a
	}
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
