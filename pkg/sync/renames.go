package sync

import (
	"fmt"
	"strings"

	"github.com/cpave3/staccato/pkg/backup"
	stcontext "github.com/cpave3/staccato/pkg/context"
	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/restack"
	"github.com/cpave3/staccato/pkg/stackmeta"
)

// Renamed is a branch that another clone renamed, and this one after it.
type Renamed struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// followRenames renames the branches here that another clone renamed. Where
// the new name is here too, the old one leaves the stack instead and its git
// branch stays, unless it has work of its own. A branch that cannot be renamed
// stays as it is, and result says why.
//
// It returns the branch that is checked out, which was current, and the branch
// whose lineage the sync is for: the same, unless that left the stack.
func followRenames(sc *stcontext.StaccatoContext, result *Result, current string, dryRun bool) (checkedOut, lineageOf string, err error) {
	renames, err := renamesToFollow(sc)
	if err != nil {
		return current, current, err
	}
	checkedOut, lineageOf = current, current
	for _, r := range renames {
		if dryRun {
			result.Notices = append(result.Notices, fmt.Sprintf("'%s' was renamed to '%s' in another clone; 'st sync' will follow", r.From, r.To))
			continue
		}
		followed, err := followRename(sc, result, r)
		if err != nil {
			return checkedOut, lineageOf, err
		}
		if followed && lineageOf == r.From {
			lineageOf = r.To
		}
	}
	if !sc.Git.LocalBranchExists(current) && sc.Git.LocalBranchExists(lineageOf) {
		checkedOut = lineageOf
	}
	return checkedOut, lineageOf, nil
}

// renamesToFollow returns the renames that are to be made here. A branch that
// would share its name with a tag stops the sync: git takes the name for the
// tag, and so would the sync, which deletes what it finds merged.
func renamesToFollow(sc *stcontext.StaccatoContext) ([]stackmeta.Rename, error) {
	renames, err := sc.Meta().Renames(sc.Graph)
	if err != nil {
		return nil, fmt.Errorf("failed to look for branches renamed in another clone: %w", err)
	}
	var follow []stackmeta.Rename
	for _, r := range renames {
		if r.ToLocal && r.Edited {
			continue // told as taken out of its stack
		}
		if sc.Git.RefExists("refs/tags/" + r.To) {
			return nil, fmt.Errorf("'%s' was renamed to '%s' in another clone, but there is a tag '%s' here: rename or delete the tag, then run 'st sync' again", r.From, r.To, r.To)
		}
		follow = append(follow, r)
	}
	return follow, nil
}

// followRename makes one rename here and tells result of it. It reports whether
// the branch has its new name's place in the stack now.
func followRename(sc *stcontext.StaccatoContext, result *Result, r stackmeta.Rename) (bool, error) {
	if r.ToLocal {
		if err := sc.ReplaceRenamed(r.From, r.To); err != nil {
			return false, err
		}
		result.Notices = append(result.Notices, fmt.Sprintf("'%s' is called '%s' now, and both are here: '%s' is out of its stack (the branch stays; to delete it: git branch -D %s)", r.From, r.To, r.From, r.From))
		return true, nil
	}
	reason, err := rename(sc, r)
	if err != nil {
		return false, err
	}
	if reason != "" {
		result.Notices = append(result.Notices, fmt.Sprintf("'%s' was renamed to '%s' in another clone, but not here: %s", r.From, r.To, reason))
		return false, nil
	}
	result.RenamedBranches = append(result.RenamedBranches, Renamed{r.From, r.To})
	if err := moveUpstream(sc.Git, r); err != nil {
		result.Notices = append(result.Notices, fmt.Sprintf("'%s' still tracks 'origin/%s': %s", r.To, r.From, firstLine(err)))
	}
	if err := backup.NewManager(sc.Git, sc.RepoPath).RenameBackups(r.From, r.To); err != nil {
		result.Notices = append(result.Notices, fmt.Sprintf("some automatic backups keep the name '%s': %s", r.From, firstLine(err)))
	}
	return true, nil
}

// rename gives a branch here its new name, with its place in the stack. It
// returns why it could not, or "".
func rename(sc *stcontext.StaccatoContext, r stackmeta.Rename) (reason string, err error) {
	stopped, err := restack.StoppedRestack(sc.Git, r.From)
	if err != nil {
		return "", err
	}
	if stopped != "" {
		return "a restack of it is stopped on a conflict at " + stopped, nil
	}
	// codeeval-ignore lost-errors/error-to-success: the reason is returned, and told by the caller; the sync goes on
	if err := sc.Git.RenameBranch(r.From, r.To); err != nil {
		return firstLine(err), nil
	}
	if err := sc.ReplaceRenamed(r.From, r.To); err != nil {
		if undoErr := sc.Git.RenameBranch(r.To, r.From); undoErr != nil {
			return "", fmt.Errorf("failed to follow the rename of '%s': %w (and to take it back: %v)", r.From, err, undoErr)
		}
		return "", fmt.Errorf("failed to follow the rename of '%s': %w", r.From, err)
	}
	return "", nil
}

// moveUpstream makes a renamed branch that tracks origin's branch of the old
// name track that of the new one, if this clone knows of it.
func moveUpstream(g *git.Runner, r stackmeta.Rename) error {
	if !g.Tracks(r.To, "origin", r.From) {
		return nil
	}
	if !g.RemoteBranchExists(r.To) {
		return g.UnsetUpstream(r.To)
	}
	_, err := g.Run("branch", "--quiet", "--set-upstream-to=origin/"+r.To, r.To)
	return err
}

// firstLine is the first line git printed for a command that failed.
func firstLine(err error) string {
	msg := err.Error()
	if _, out, ok := strings.Cut(msg, "\nOutput: "); ok {
		msg = out
	}
	line, _, _ := strings.Cut(strings.TrimSpace(msg), "\n")
	return line
}
