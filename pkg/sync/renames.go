package sync

import (
	"fmt"
	"strings"

	"github.com/cpave3/staccato/pkg/backup"
	stcontext "github.com/cpave3/staccato/pkg/context"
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
// It returns the branch whose lineage the sync is for: current, or what that
// is called now.
func followRenames(sc *stcontext.StaccatoContext, result *Result, current string, dryRun bool) (string, error) {
	renames, err := sc.Meta().Renames(sc.Graph)
	if err != nil {
		return current, fmt.Errorf("failed to look for branches renamed in another clone: %w", err)
	}
	for _, r := range renames {
		if r.ToLocal && r.Edited {
			continue // told as taken out of its stack
		}
		if dryRun {
			result.Notices = append(result.Notices, fmt.Sprintf("'%s' was renamed to '%s' in another clone; 'st sync' will follow", r.From, r.To))
			continue
		}
		if r.ToLocal {
			if err := sc.ReplaceRenamed(r.From, r.To); err != nil {
				return current, err
			}
			result.Notices = append(result.Notices, fmt.Sprintf("'%s' is called '%s' now, and both are here: '%s' is out of its stack (the branch stays; to delete it: git branch -D %s)", r.From, r.To, r.From, r.From))
		} else if reason, err := rename(sc, r); err != nil {
			return current, err
		} else if reason != "" {
			result.Notices = append(result.Notices, fmt.Sprintf("'%s' was renamed to '%s' in another clone, but not here: %s", r.From, r.To, reason))
			continue
		} else {
			result.RenamedBranches = append(result.RenamedBranches, Renamed{r.From, r.To})
			if err := backup.NewManager(sc.Git, sc.RepoPath).RenameBackups(r.From, r.To); err != nil {
				result.Notices = append(result.Notices, fmt.Sprintf("some automatic backups keep the name '%s': %s", r.From, firstLine(err)))
			}
		}
		if current == r.From {
			current = r.To
		}
	}
	return current, nil
}

// rename gives a branch here its new name, with its place in the stack. It returns why it could not, or "".
func rename(sc *stcontext.StaccatoContext, r stackmeta.Rename) (reason string, err error) {
	stopped, err := restack.StoppedRestack(sc.Git, r.From)
	if err != nil {
		return "", err
	}
	if stopped != "" {
		return "a restack of it is stopped on a conflict at " + stopped, nil
	}
	if err := sc.Git.RenameBranch(r.From, r.To); err != nil {
		return firstLine(err), nil
	}
	if sc.Git.Tracks(r.To, "origin", r.From) {
		// A convenience, which the next push sets too.
		if sc.Git.RemoteBranchExists(r.To) {
			_, _ = sc.Git.Run("branch", "--quiet", "--set-upstream-to=origin/"+r.To, r.To)
		} else {
			_ = sc.Git.UnsetUpstream(r.To)
		}
	}
	if err := sc.ReplaceRenamed(r.From, r.To); err != nil {
		if undoErr := sc.Git.RenameBranch(r.To, r.From); undoErr != nil {
			return "", fmt.Errorf("failed to follow the rename of '%s': %w (and to take it back: %v)", r.From, err, undoErr)
		}
		return "", fmt.Errorf("failed to follow the rename of '%s': %w", r.From, err)
	}
	return "", nil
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
