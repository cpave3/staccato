package main

import (
	"fmt"

	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/restack"
	"github.com/spf13/cobra"
)

func modifyCmd() *cobra.Command {
	var all bool
	var message string

	cmd := &cobra.Command{
		Use:   "modify",
		Short: "Amend the current branch's last commit and restack above it",
		Long: `Amends the last commit of the current branch with the staged changes, keeping
its message, and then restacks every branch above it. Use it to fold a fix
into a branch in the middle of a stack.

--all stages every change in the working tree first, like 'git add -A'.
--message replaces the commit message; given alone, it only rewords the commit.

To add a separate commit instead of amending, commit with git, then run
'st top' and 'st restack'. If the restack stops on a conflict, resolve it and
run 'st continue'.`,
		Example: `st modify --all
st modify --all --message "feat: add order API"
st modify --message "feat: add order API"`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, gitRunner, printer, current, err := currentStackBranch()
			if err != nil {
				return err
			}
			if current == g.Root {
				return fmt.Errorf("cannot modify root branch")
			}
			if err := amend(gitRunner, all, message); err != nil {
				return err
			}

			newHead, _ := gitRunner.GetCommitSHA(current)
			b := g.Branches[current]
			g.UpdateBranch(current, b.BaseSHA, newHead)

			downstream := restack.GetDownstreamBranches(g, current)
			if len(downstream) == 0 {
				if err := saveContext(g, gitRunner.RepoPath(), gitRunner); err != nil {
					return fmt.Errorf("failed to save graph: %w", err)
				}
				printer.Success("Modified '%s'", current)
				return nil
			}

			branches := append([]string{current}, downstream...)
			if err := ensureLocal(g, gitRunner, printer, append([]string{b.Parent}, branches...)); err != nil {
				return err
			}
			restacked, err := restackAndReturn(g, gitRunner, printer, branches)
			if err != nil {
				return err
			}
			printer.Success("Modified '%s' and restacked %d downstream branches", current, restacked)
			return nil
		},
	}

	cmd.Flags().BoolVarP(&all, "all", "a", false, "Stage every change in the working tree before amending")
	cmd.Flags().StringVarP(&message, "message", "m", "", "Replace the commit message with `text`")

	return cmd
}

// amend amends the last commit: with every change in the working tree staged
// first when all is set, and with message as its message when it is given.
// Without a message there has to be something to fold in.
func amend(gitRunner *git.Runner, all bool, message string) error {
	if all {
		if _, err := gitRunner.Run("add", "-A"); err != nil {
			return fmt.Errorf("failed to stage changes: %w", err)
		}
	}
	args := []string{"commit", "--amend", "-m", message}
	if message == "" {
		hasChanges, err := gitRunner.HasUncommittedChanges()
		if err != nil {
			return fmt.Errorf("failed to check changes: %w", err)
		}
		staged, _ := gitRunner.Diff(true, nil)
		if !hasChanges && staged == "" {
			return fmt.Errorf("nothing to modify — stage changes or use --all or --message")
		}
		args = []string{"commit", "--amend", "--no-edit"}
	}
	if _, err := gitRunner.Run(args...); err != nil {
		return fmt.Errorf("failed to amend commit: %w", err)
	}
	return nil
}
