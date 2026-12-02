package main

import (
	"fmt"

	"github.com/cpave3/staccato/pkg/attach"
	"github.com/cpave3/staccato/pkg/backup"
	gitpkg "github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/graph"
	"github.com/cpave3/staccato/pkg/output"
	"github.com/cpave3/staccato/pkg/restack"
	"github.com/spf13/cobra"
)

func restoreCmd() *cobra.Command {
	var all bool

	cmd := &cobra.Command{
		Use:   "restore [branch]",
		Short: "Put a branch back from its automatic backup",
		Long: `Commands that restack back up the branches they rewrite and remove the backups
when they succeed, so a backup is left only when one failed or was
interrupted. This resets the branch to its most recent such backup and checks
it out; without [branch], the current branch.

--all restores every branch of the current stack that has a backup, after
aborting a rebase that is still in progress.

For a restack that stopped on a conflict, 'st abort' is the usual way back.
Snapshots made by 'st backup' are not used here: see 'st backup --help'.`,
		Example: `st restore
st restore feature/api
st restore --all`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			g, git, printer, _, err := getContext()
			if err != nil {
				return err
			}
			if all {
				return restoreStack(g, git, printer)
			}
			var branch string
			if len(args) > 0 {
				branch = args[0]
			} else {
				branch, _ = git.GetCurrentBranch()
			}
			return restoreBranch(g, git, printer, branch)
		},
	}

	cmd.Flags().BoolVar(&all, "all", false, "Restore every branch of the current stack that has a backup")

	return withArgs(cmd, argDoc{"branch", "Branch to restore (default: the current branch)"})
}

// restoreBranch resets branch to its most recent automatic backup and fits its
// base and head in the graph to it.
func restoreBranch(g *graph.Graph, git *gitpkg.Runner, printer *output.Printer, branch string) error {
	backupMgr := backup.NewManager(git, git.RepoPath())
	backups, err := backupMgr.ListBackups(branch)
	if err != nil || len(backups) == 0 {
		return fmt.Errorf("no backups found for branch '%s'", branch)
	}
	if err := backupMgr.RestoreBackup(branch, backups[0]); err != nil {
		return fmt.Errorf("failed to restore backup: %w", err)
	}
	printer.BackupRestored(branch)

	b, exists := g.GetBranch(branch)
	if !exists {
		return nil
	}
	base, head, err := repairedBranch(git, branch, b)
	if err != nil {
		return err
	}
	g.UpdateBranch(branch, base, head)
	return saveContext(g, git.RepoPath(), git)
}

// restoreStack aborts a rebase in progress, restores every branch of the
// current stack that has an automatic backup, and fits the graph to them.
func restoreStack(g *graph.Graph, git *gitpkg.Runner, printer *output.Printer) error {
	// git refuses to check out during a rebase.
	if inProgress, _ := git.IsRebaseInProgress(); inProgress {
		if err := git.RebaseAbort(); err != nil {
			printer.Error("Failed to abort in-progress rebase: %v", err)
			return fmt.Errorf("failed to abort rebase: %w", err)
		}
	}

	currentBranch, _ := git.GetCurrentBranch()
	root := attach.NewAttacher(git, printer).FindRoot(g, currentBranch)
	if root == "" {
		root = g.Root
	}
	branches := restack.GetStackBranches(g, root)
	restoreBackups(git, printer, branches)

	for _, branch := range branches {
		b, exists := g.GetBranch(branch)
		if branch == g.Root || !exists || !git.LocalBranchExists(branch) {
			continue
		}
		base, head, err := restoredPlace(git, branch, b)
		if err != nil {
			return err
		}
		g.UpdateBranch(branch, base, head)
	}
	if err := saveContext(g, git.RepoPath(), git); err != nil {
		return err
	}
	restack.ClearRestackState(git)
	return nil
}

// restoreBackups resets each of branches that has an automatic backup to its
// most recent one. A branch that cannot be restored is reported and skipped.
func restoreBackups(git *gitpkg.Runner, printer *output.Printer, branches []string) {
	backupMgr := backup.NewManager(git, git.RepoPath())
	for _, branch := range branches {
		backups, _ := backupMgr.ListBackups(branch)
		if len(backups) == 0 {
			continue
		}
		if err := backupMgr.RestoreBackup(branch, backups[0]); err != nil {
			printer.Error("Failed to restore %s: %v", branch, err)
			continue
		}
		printer.BackupRestored(branch)
	}
}

// restoredPlace returns the base and head of a branch restored with the rest
// of its stack. Full-stack backups may predate a parent rewrite; after
// restoring every branch, their shared history is the available fork point.
func restoredPlace(git *gitpkg.Runner, branch string, b *graph.Branch) (base, head string, err error) {
	if base, head, err := repairedBranch(git, branch, b); err == nil {
		return base, head, nil
	}
	if base, err = git.GetMergeBase(branch, b.Parent); err != nil {
		return "", "", err
	}
	if head, err = git.GetCommitSHA(branch); err != nil {
		return "", "", err
	}
	return base, head, nil
}
