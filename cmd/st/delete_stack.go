package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/hooks"
	"github.com/cpave3/staccato/pkg/restack"
	"github.com/spf13/cobra"
)

func deleteStackCmd() *cobra.Command {
	var branches bool
	var force bool

	cmd := &cobra.Command{
		Use:   "delete-stack",
		Short: "Take the whole current stack out of st",
		Long: `Removes every branch of the current lineage from the stack and checks out the
trunk. The git branches are kept unless --branches is given. If stacks are
published ('st graph publish'), the next 'st sync' takes the stack off origin,
so that new clones do not have it; a clone that has the branches keeps them in
its stack and is told.

With --branches, a stack that has branches which were never pushed is refused
unless --force is given too. Cannot be run from the trunk.`,
		Example: `st delete-stack
st delete-stack --branches
st delete-stack --branches --force`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, gitRunner, printer, repoPath, err := getContext()
			if err != nil {
				return err
			}

			if err := requireBranch(gitRunner); err != nil {
				return err
			}

			currentBranch, _ := gitRunner.GetCurrentBranch()

			// Cannot run on root branch
			if currentBranch == g.Root {
				return fmt.Errorf("cannot delete-stack while on the root branch '%s'", g.Root)
			}

			toRemove := slices.DeleteFunc(restack.GetLineage(g, currentBranch), func(b string) bool { return b == g.Root })
			if len(toRemove) == 0 {
				printer.Println("No branches to remove.")
				return nil
			}

			printer.Println("Removing %d branch(es) from stack: %s", len(toRemove), strings.Join(toRemove, ", "))

			if branches && !force {
				if unpushed := unpushedBranches(gitRunner, toRemove); len(unpushed) > 0 {
					return fmt.Errorf("branches not pushed to remote: %s\nUse --force to delete anyway", strings.Join(unpushed, ", "))
				}
			}

			// Parents are read before the branches leave the graph, for the hooks.
			parents := make(map[string]string)
			for _, b := range toRemove {
				if info, exists := g.GetBranch(b); exists {
					parents[b] = info.Parent
				}
			}
			// Leaves first.
			for i := len(toRemove) - 1; i >= 0; i-- {
				g.RemoveBranch(toRemove[i])
			}

			if err := saveContext(g, repoPath, gitRunner); err != nil {
				return fmt.Errorf("failed to save graph: %w", err)
			}

			if err := gitRunner.CheckoutBranch(g.Root); err != nil {
				return fmt.Errorf("failed to checkout root branch '%s': %w", g.Root, err)
			}

			if branches {
				for _, b := range toRemove {
					if err := gitRunner.DeleteBranch(b, true); err != nil {
						printer.Warning("failed to delete git branch '%s': %v", b, err)
					}
				}
			}

			printer.Success("Deleted stack (%d branches removed), now on '%s'", len(toRemove), g.Root)

			hookRunner := hooks.NewRunner(repoPath)
			for _, b := range toRemove {
				hookRunner.Fire(hooks.Context{
					Event:    hooks.PostBranchDelete,
					RepoPath: repoPath,
					Branch:   b,
					Data:     map[string]any{"parent": parents[b]},
				})
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&branches, "branches", false, "Delete the git branches as well")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "With --branches, delete branches that were never pushed too")

	return cmd
}

// unpushedBranches returns those of names that origin does not have; none when
// there is no remote to push to.
func unpushedBranches(gitRunner *git.Runner, names []string) []string {
	if hasRemote, _ := gitRunner.HasRemote(); !hasRemote {
		return nil
	}
	var unpushed []string
	for _, name := range names {
		if !gitRunner.RemoteBranchExists(name) {
			unpushed = append(unpushed, name)
		}
	}
	return unpushed
}
