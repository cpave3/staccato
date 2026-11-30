package stackmeta

import (
	"fmt"
	"strings"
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
	r, err := s.readRefs()
	if err != nil {
		return nil, nil, err
	}
	synced, err := s.loadSynced()
	if err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		local, published := r.heads[name], r.tracking[name]
		if local == "" || published == "" || local == published || s.contains(local, published) {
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
		a := synced[name]
		a.Head = published
		synced[name] = a
		updated = append(updated, name)
	}
	if len(updated) > 0 {
		err = s.saveSynced(synced)
	}
	return updated, blocked, err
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
