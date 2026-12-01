package main

import (
	"fmt"
	"io"

	"github.com/cpave3/staccato/pkg/backup"
	stcontext "github.com/cpave3/staccato/pkg/context"
	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/graph"
	"github.com/cpave3/staccato/pkg/hooks"
	"github.com/cpave3/staccato/pkg/output"
	"github.com/cpave3/staccato/pkg/restack"
	"github.com/spf13/cobra"
)

// takePublished moves the branches another clone published new commits of, and
// this one did not change, to those commits. It uses what was last fetched.
func takePublished(g *graph.Graph, gitRunner *git.Runner, repoPath string, printer *output.Printer, branches []string) error {
	sc := stcontext.NewContext(g, gitRunner, repoPath)
	updated, blocked, err := sc.TakePublished(branches)
	for _, name := range updated {
		printer.Println("Updated '%s' to origin's", name)
	}
	for _, b := range blocked {
		printer.Warning("%s", b.Reason)
	}
	return err
}

func restackCmd() *cobra.Command {
	var toCurrent bool
	cmd := &cobra.Command{
		Use:   "restack",
		Short: "Rebase the branches of the current stack onto their parents",
		Long: `Rebases each branch, from the trunk upwards, onto its parent, so that every
branch contains its parent's latest commits. Run it after a branch lower in
the stack has changed.

Run it from the tip of the stack ('st top'). From a branch that has children
it refuses unless --to-current is given, which restacks the branches from the
trunk up to the current one and leaves the branches above untouched.

The branches are backed up first, and the backups are removed when the restack
succeeds. It prints a line on standard error as it starts each branch
("Restacking [2/5] my-branch"). On a conflict it stops: resolve the files, 'git add' them, and run
'st continue', or run 'st abort' to put every branch back. Commit or stash
uncommitted changes before restacking.`,
		Example: `st restack
st restack --to-current`,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, git, printer, repoPath, err := getContext()
			if err != nil {
				return err
			}

			if err := requireBranch(git); err != nil {
				return err
			}

			checkStaleness(g, git, printer)

			warnDirtyTree(git, printer)

			currentBranch, _ := git.GetCurrentBranch()

			// Check if current branch is in the stack
			if currentBranch != g.Root {
				if _, exists := g.GetBranch(currentBranch); !exists {
					return fmt.Errorf("current branch '%s' is not in the stack", currentBranch)
				}
			}

			// Get only the current lineage (not all branches under root)
			lineageBranches := restack.GetLineage(g, currentBranch)

			if err := ensureLocal(g, git, printer, lineageBranches); err != nil {
				return err
			}

			// Check if we're at the tip
			if !restack.IsBranchAtTip(g, currentBranch) {
				if !toCurrent {
					printer.Warning("You are not at the tip of your stack lineage")
					printer.Println("  Use --to-current to restack only up to '%s'", currentBranch)
					printer.Println("  Or switch to the tip branch and run 'st restack'")
					return fmt.Errorf("specify --to-current or switch to the tip branch")
				}
				lineageBranches = restack.GetAncestors(g, currentBranch)
			}

			for _, name := range lineageBranches {
				if !git.LocalBranchExists(name) {
					return fmt.Errorf("'%s' is not in this clone, and was probably merged or deleted: take it out of the stack with 'st detach %s'", name, name)
				}
			}

			// Fire pre-restack hook (can block)
			hookRunner := hooks.NewRunner(repoPath)
			if err := hookRunner.Fire(hooks.Context{
				Event:    hooks.PreRestack,
				RepoPath: repoPath,
				Branch:   currentBranch,
			}); err != nil {
				return fmt.Errorf("pre-restack hook: %w", err)
			}

			if err := takePublished(g, git, repoPath, printer, lineageBranches); err != nil {
				return err
			}

			printer.RestackStart(currentBranch)

			// Create backup manager
			backupMgr := backup.NewManager(git, repoPath)

			// Perform restack for this lineage only
			engine := restack.NewEngine(git, backupMgr)
			engine.Progress = restackProgressPrinter(cmd.ErrOrStderr())
			result, err := engine.RestackLineage(g, currentBranch, lineageBranches)

			// Save graph state (even if there was an error)
			saveContext(g, repoPath, git)

			if err != nil {
				if result.Conflicts {
					// Save restack state so continue knows the lineage
					restack.SaveRestackState(git, &restack.RestackState{
						Lineage: lineageBranches,
					})
					printer.ConflictDetected(result.ConflictsAt)

					hookRunner.Fire(hooks.Context{
						Event:    hooks.PostRestackConflict,
						RepoPath: repoPath,
						Branch:   currentBranch,
						Data:     map[string]any{"conflict_branch": result.ConflictsAt},
					})

					return fmt.Errorf("conflict during restack at '%s' — resolve the conflicts and run 'st continue'", result.ConflictsAt)
				}

				// Check if we should restore
				if len(result.Backups) > 0 {
					printer.Error("Restack failed, run 'st restore' to recover")
				}
				return err
			}

			// Cleanup backups and restack state on success
			restack.ClearRestackState(git)
			if len(result.Backups) > 0 {
				backupMgr.CleanupStackBackups(lineageBranches)
			}

			printer.RestackComplete(len(result.Completed))

			hookRunner.Fire(hooks.Context{
				Event:    hooks.PostRestack,
				RepoPath: repoPath,
				Branch:   currentBranch,
				Data:     map[string]any{"restacked_count": len(result.Completed)},
			})

			return nil
		},
	}
	cmd.Flags().BoolVar(&toCurrent, "to-current", false, "Restack from the trunk up to the current branch only")
	return cmd
}

// restackProgressPrinter returns a restack Engine Progress callback that writes
// one line to w as each branch starts, so a long restack shows where it is up
// to.
func restackProgressPrinter(w io.Writer) func(branch string, index, total int) {
	return func(branch string, index, total int) {
		fmt.Fprintf(w, "Restacking [%d/%d] %s\n", index, total, branch)
	}
}
