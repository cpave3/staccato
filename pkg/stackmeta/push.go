package stackmeta

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cpave3/staccato/pkg/git"
)

// PushBranch pushes a branch to origin together with its metadata, atomically:
// both arrive or neither does. Metadata that changed on origin since the last
// fetch makes it fail, so that another clone's edit is not overwritten unseen.
//
// When origin takes the branch but not the metadata (it refuses the ref, or
// cannot push atomically), the branch is pushed alone and metaErr says why the
// metadata was not.
func (s *Store) PushBranch(name string, force bool) (metaErr, err error) {
	if !s.enabled {
		return nil, s.git.Push(name, force)
	}
	r, err := s.readRefs()
	if err != nil {
		return nil, err
	}
	synced, err := s.loadSynced()
	if err != nil {
		return nil, err
	}
	ref, local := RefPrefix+name, r.local[name]
	if synced[name].Pending != "" {
		if err := s.git.Push(name, force); err != nil {
			return nil, err
		}
		return errPending(name), s.recordPush(name, "")
	}
	kept, err := s.keptBack(r, synced, false)
	if err != nil {
		return nil, err
	}
	if kept[name] {
		local = ""
	}
	if local == "" || local == r.fetched[name] {
		if err := s.git.Push(name, force); err != nil {
			return nil, err
		}
		return nil, s.recordPush(name, local)
	}
	entries, _, err := s.readEntries(r)
	if err != nil {
		return nil, err
	}
	if missing := unplaced(name, r, entries); missing != "" {
		if err := s.git.Push(name, force); err != nil {
			return nil, err
		}
		return &Unplaced{Branch: name, Missing: missing}, s.recordPush(name, "")
	}

	args := []string{"--atomic", "-u", lease(ref, r.fetched[name])}
	if force {
		args = append(args, "--force-with-lease")
	}
	args = append(args, remote, name, ref+":"+ref)
	atomicErr := s.git.PushArgs(name, args...)
	if atomicErr == nil {
		return nil, s.recordPush(name, local)
	}
	reason := metaReason(atomicErr, ref)
	if now, err := s.onRemote(ref); err != nil || now != r.fetched[name] {
		if err != nil {
			// The remote cannot be asked, so the push failed for want of it.
			return nil, atomicErr
		}
		return nil, &git.PushError{Ref: name, Reason: fmt.Sprintf("origin's stack metadata for %s changed since it was fetched: run 'st sync' again", name)}
	}
	if err := s.git.Push(name, force); err != nil {
		return nil, err
	}
	if err := s.recordPush(name, ""); err != nil {
		return nil, err
	}
	var pushErr *git.PushError
	if errors.As(atomicErr, &pushErr) && reason != "" {
		return &git.PushError{Ref: ref, Reason: reason, Output: pushErr.Output}, nil
	}
	return atomicErr, nil
}

// Unplaced is metadata that was not pushed, because no other clone could place
// the branch: Missing, below it, has none on origin.
type Unplaced struct {
	Branch  string
	Missing string
}

func (u *Unplaced) Error() string {
	return fmt.Sprintf("'%s' is stacked on '%s', whose place in the stack is not on origin yet: run 'st sync' on '%s' to publish both", u.Branch, u.Missing, u.Missing)
}

// unplaced is the branch that keeps name from being placed by a clone that has
// only what is on origin, or "".
func unplaced(name string, r refs, entries map[string]Entry) string {
	seen := map[string]bool{name: true}
	for e := entries[r.local[name]]; e.Parent != e.Trunk; {
		parent := e.Parent
		if r.fetched[parent] == "" || seen[parent] {
			return parent
		}
		seen[parent] = true
		e = entries[r.fetched[parent]]
	}
	return ""
}

// behindOrigin reports that another clone changed or removed the metadata on
// origin, and this one has not edited it since the two agreed. What is here
// stays, but is not pushed over origin's.
func behindOrigin(local, fetched string, a agreed) bool {
	return local != "" && local == a.Meta && fetched != local
}

// keptBack is the branches whose metadata stays off origin because another
// clone changed or removed it. One that was removed is published again if a
// branch that origin has, or is about to be given (onOrigin false), is stacked
// on it: without the branches below it, no other clone could place that one.
func (s *Store) keptBack(r refs, synced map[string]agreed, onOrigin bool) (map[string]bool, error) {
	kept := map[string]bool{}
	for name, local := range r.local {
		if behindOrigin(local, r.fetched[name], synced[name]) {
			kept[name] = true
		}
	}
	if len(kept) == 0 {
		return kept, nil
	}
	entries, _, err := s.readEntries(r)
	if err != nil {
		return nil, err
	}
	needed := map[string]bool{}
	for name, local := range r.local {
		if kept[name] || onOrigin && r.fetched[name] == "" {
			continue
		}
		for parent := entries[local].Parent; kept[parent] && !needed[parent]; parent = entries[r.local[parent]].Parent {
			needed[parent] = true
		}
	}
	for name := range needed {
		if r.fetched[name] == "" {
			delete(kept, name)
		}
	}
	return kept, nil
}

func errPending(name string) error {
	return fmt.Errorf("the stack metadata of %s could not be written in this clone", name)
}

// lease lets a push replace ref only while origin has oid there ("" for no ref).
func lease(ref, oid string) string {
	return "--force-with-lease=" + ref + ":" + oid
}

// onRemote is the object origin has at ref now, or "".
func (s *Store) onRemote(ref string) (string, error) {
	out, err := s.git.Output(nil, "", "ls-remote", remote, ref)
	if err != nil {
		return "", err
	}
	oid, _, _ := strings.Cut(out, "\t")
	return oid, nil
}

// metaReason is the line of a failed push that speaks of ref, or "".
func metaReason(err error, ref string) string {
	var pushErr *git.PushError
	if !errors.As(err, &pushErr) {
		return ""
	}
	for _, line := range strings.Split(pushErr.Output, "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "!") && strings.Contains(line, " "+ref+" ") {
			return line
		}
	}
	return ""
}

// recordPush notes that origin now has the branch's local commit and, unless
// meta is "", that metadata.
func (s *Store) recordPush(name, meta string) error {
	r, err := s.readRefs()
	if err != nil {
		return err
	}
	synced, err := s.loadSynced()
	if err != nil {
		return err
	}
	a := synced[name]
	a.Head = r.heads[name]
	if meta != "" {
		a.Meta = meta
		if r.fetched[name] != meta {
			if err := s.updateRefs(TrackingPrefix, map[string]string{name: meta}); err != nil {
				return err
			}
		}
	}
	synced[name] = a
	return s.saveSynced(synced)
}

// Failure is metadata that could not be pushed.
type Failure struct {
	Branch string
	Err    error
}

// PushPending publishes the metadata edits that need no branch pushed: the
// metadata of branches origin has at the same commit, and the removal of
// branches taken out of their stack here. It returns the branches updated and
// removed on origin. Branches in skip are left for another time.
func (s *Store) PushPending(skip map[string]bool) (updated, removed []string, failures []Failure, err error) {
	if !s.enabled {
		return nil, nil, nil, nil
	}
	r, err := s.readRefs()
	if err != nil {
		return nil, nil, nil, err
	}
	synced, err := s.loadSynced()
	if err != nil {
		return nil, nil, nil, err
	}
	kept, err := s.keptBack(r, synced, true)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(synced)) {
		if synced[name].Pending != "" && !skip[name] {
			failures = append(failures, Failure{name, errPending(name)})
		}
	}
	entries, _, err := s.readEntries(r)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, name := range parentsFirst(r.local, entries) {
		local, tracking := r.local[name], r.tracking[name]
		if kept[name] || synced[name].Pending != "" {
			continue
		}
		if skip[name] || local == r.fetched[name] || tracking == "" || r.tip(name) != tracking {
			continue
		}
		if err := s.PushMetadata(name); err != nil {
			failures = append(failures, Failure{name, err})
			continue
		}
		updated = append(updated, name)
	}
	for _, name := range slices.Sorted(maps.Keys(r.fetched)) {
		// Metadata never held here was not removed here.
		if r.local[name] != "" || synced[name].Meta == "" || synced[name].Pending != "" {
			continue
		}
		if err := s.pushMeta(name, "", r.fetched[name]); err != nil {
			failures = append(failures, Failure{name, err})
			continue
		}
		removed = append(removed, name)
	}
	return updated, removed, failures, s.forget(removed)
}

// parentsFirst is the branches with metadata, each after the one it is on.
func parentsFirst(local map[string]string, entries map[string]Entry) []string {
	var names []string
	seen := map[string]bool{}
	var visit func(name string)
	visit = func(name string) {
		if seen[name] || local[name] == "" {
			return
		}
		seen[name] = true
		visit(entries[local[name]].Parent)
		names = append(names, name)
	}
	for _, name := range slices.Sorted(maps.Keys(local)) {
		visit(name)
	}
	return names
}

// PushMetadata pushes a branch's metadata without the branch. The metadata has
// to describe the branch as it is on origin.
func (s *Store) PushMetadata(name string) error {
	if !s.enabled {
		return nil
	}
	r, err := s.readRefs()
	if err != nil {
		return err
	}
	synced, err := s.loadSynced()
	if err != nil {
		return err
	}
	if synced[name].Pending != "" {
		return errPending(name)
	}
	local := r.local[name]
	if local == "" {
		return fmt.Errorf("%s has no metadata", name)
	}
	if local == r.fetched[name] || r.fetched[name] != "" && behindOrigin(local, r.fetched[name], synced[name]) {
		return nil
	}
	entries, _, err := s.readEntries(r)
	if err != nil {
		return err
	}
	if missing := unplaced(name, r, entries); missing != "" {
		return &Unplaced{Branch: name, Missing: missing}
	}
	if err := s.pushMeta(name, RefPrefix+name, r.fetched[name]); err != nil {
		return err
	}
	a := synced[name]
	a.Meta = local
	synced[name] = a
	if err := s.updateRefs(TrackingPrefix, map[string]string{name: local}); err != nil {
		return err
	}
	return s.saveSynced(synced)
}

// pushMeta points origin's metadata ref for name at src ("" deletes it), if it
// still is at expected.
func (s *Store) pushMeta(name, src, expected string) error {
	ref := RefPrefix + name
	return s.git.PushArgs(ref, lease(ref, expected), remote, src+":"+ref)
}

// forget drops what is recorded of branches whose metadata is gone everywhere,
// but not that a branch which still exists was taken out of its stack here.
func (s *Store) forget(names []string) error {
	if len(names) == 0 {
		return nil
	}
	r, err := s.readRefs()
	if err != nil {
		return err
	}
	synced, err := s.loadSynced()
	if err != nil {
		return err
	}
	changes := map[string]string{}
	for _, name := range names {
		if r.fetched[name] != "" {
			changes[name] = ""
		}
		delete(synced, name)
		if r.tip(name) != "" {
			synced[name] = agreed{Detached: true}
		}
	}
	if err := s.updateRefs(TrackingPrefix, changes); err != nil {
		return err
	}
	return s.saveSynced(synced)
}

// Orphans returns the branches of names that exist neither here nor on origin
// although origin has metadata for them: merged and deleted by someone without
// st. It asks origin, because a clone need not track every branch.
func (s *Store) Orphans(names []string) ([]string, error) {
	if !s.enabled {
		return nil, nil
	}
	r, err := s.readRefs()
	if err != nil {
		return nil, err
	}
	var candidates []string
	for _, name := range names {
		if r.fetched[name] != "" && r.tip(name) == "" {
			candidates = append(candidates, name)
		}
	}
	return s.notOnOrigin(candidates)
}

// Retired returns the branches of names, whose metadata another clone removed,
// that origin no longer has either, and that are here what they last were
// there: whoever merged or deleted them had all that this clone has.
func (s *Store) Retired(names []string) ([]string, error) {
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
	var candidates []string
	for _, name := range names {
		if r.tracking[name] == "" && r.heads[name] != "" && r.heads[name] == synced[name].Head {
			candidates = append(candidates, name)
		}
	}
	return s.notOnOrigin(candidates)
}

// notOnOrigin returns the branches of names that origin does not have.
func (s *Store) notOnOrigin(names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	args := []string{"ls-remote", "--heads", remote}
	for _, name := range names {
		args = append(args, "refs/heads/"+name)
	}
	out, err := s.git.Output(nil, "", args...)
	if err != nil {
		return nil, err
	}
	onRemote := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		if _, ref, ok := strings.Cut(line, "\t"); ok {
			onRemote[strings.TrimPrefix(ref, "refs/heads/")] = true
		}
	}
	var missing []string
	for _, name := range names {
		if !onRemote[name] {
			missing = append(missing, name)
		}
	}
	return missing, nil
}
