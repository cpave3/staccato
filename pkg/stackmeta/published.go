package stackmeta

import (
	"fmt"
	"strings"

	"github.com/cpave3/staccato/pkg/graph"
)

// Blocked is a branch that origin changed and that could not be brought up to
// date, so that pushing it would overwrite someone's work.
type Blocked struct {
	Branch string
	Reason string
}

// TakePublished moves each named branch to origin's commit when another clone
// published a new one and this clone has no work of its own on the branch. A
// branch with work on both sides, or one that cannot be moved, is left alone
// and returned as blocked. A branch this clone rewrote on top of what origin
// has is neither: it is the newer one.
func (s *Store) TakePublished(names []string) (updated []string, blocked []Blocked, err error) {
	if !s.enabled {
		return nil, nil, nil
	}
	r, err := s.readRefs()
	if err != nil {
		return nil, nil, err
	}
	synced, err := s.loadSynced()
	if err != nil {
		return nil, nil, err
	}
	changed := false
	record := func(name, head string) {
		a := synced[name]
		changed = changed || a.Head != head
		a.Head = head
		synced[name] = a
	}
	for _, name := range names {
		local, published := r.heads[name], r.tracking[name]
		if local == "" || published == "" || local == published {
			continue
		}
		if s.contains(local, published) {
			// Origin's commits are in the local branch. A restack may rewrite
			// them, after which nothing else would tell that they were.
			record(name, published)
			continue
		}
		head := synced[name].Head
		// What origin has was once here too: the local branch replaces it.
		if head == published || s.wasAt("refs/heads/"+name, published) {
			continue
		}
		if head != local && !s.contains(published, local) && !s.wasAt("refs/remotes/"+remote+"/"+name, local) {
			blocked = append(blocked, Blocked{name, fmt.Sprintf("%s was changed here and on origin: compare them with 'git log --oneline %s...origin/%s' and reconcile by hand", name, name, name)})
			continue
		}
		if reason := s.move(name, local, published); reason != "" {
			blocked = append(blocked, Blocked{name, reason})
			continue
		}
		record(name, published)
		updated = append(updated, name)
	}
	if changed {
		err = s.saveSynced(synced)
	}
	return updated, blocked, err
}

// FitBases gives each named branch, which TakePublished moved, a base that is
// in the commits it has now, when origin's metadata does not: an earlier st
// published the commits without any. Names come parents first. A branch whose
// base cannot be told keeps the one it has. It reports whether g changed.
func (s *Store) FitBases(g *graph.Graph, names []string) (bool, error) {
	r, err := s.readRefs()
	if err != nil {
		return false, err
	}
	changed := false
	for _, name := range names {
		b, ok := g.Branches[name]
		head := r.heads[name]
		if !ok || r.fetched[name] != "" && s.contains(head, b.BaseSHA) {
			continue
		}
		parent := r.tip(b.Parent)
		base, err := s.git.GetMergeBase(head, parent)
		if err != nil {
			continue
		}
		if p, stacked := g.Branches[b.Parent]; stacked && base != parent && s.contains(p.BaseSHA, base) {
			// The parent was rewritten since: none of its commits are in the
			// branch, so where its own begin cannot be told.
			continue
		}
		if b.BaseSHA != base {
			b.BaseSHA, changed = base, true
		}
	}
	return changed, nil
}

// wasAt reports whether ref's reflog has commit, which is how git itself tells
// that a rewritten branch was once there.
func (s *Store) wasAt(ref, commit string) bool {
	out, err := s.git.Run("merge-base", "--fork-point", ref, commit)
	return err == nil && out == commit
}

// move points a branch at another commit, in the working tree too when it is
// checked out here. It returns why it could not, or "".
func (s *Store) move(name, from, to string) string {
	if current, err := s.git.Run("symbolic-ref", "-q", "--short", "HEAD"); err == nil && current == name {
		status, err := s.git.Run("status", "--porcelain", "--untracked-files=no")
		if err != nil || status != "" {
			return fmt.Sprintf("origin has a newer %s, but it is checked out with uncommitted changes: commit or stash them and run the command again", name)
		}
		if _, err := s.git.Run("reset", "--quiet", "--keep", to); err != nil {
			_, out, _ := strings.Cut(err.Error(), "\nOutput: ")
			return fmt.Sprintf("origin has a newer %s, but git refused to check it out: %s", name, strings.TrimSpace(out))
		}
		return ""
	}
	worktree, checkedOut, err := s.git.BranchWorktree(name)
	if err != nil {
		return err.Error()
	}
	if checkedOut {
		return fmt.Sprintf("origin has a newer %s, but it is checked out in the worktree at %s: update it there", name, worktree)
	}
	if _, err := s.git.Run("update-ref", "-m", "st: take origin's", "refs/heads/"+name, to, from); err != nil {
		return err.Error()
	}
	return ""
}
