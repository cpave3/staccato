package main

import (
	"fmt"
	"slices"

	"github.com/cpave3/staccato/pkg/restack"
	"github.com/spf13/cobra"
)

func moveCmd() *cobra.Command {
	var onto string

	cmd := &cobra.Command{
		Use:   "move --onto <branch>",
		Short: "Move the current branch and its children onto a new parent",
		Long: `Makes --onto the parent of the current branch, then rebases the current branch
and every branch above it. The new parent has to be the trunk or a branch in
the stack, and cannot be one of the branches above the current one.

If the restack stops on a conflict, resolve it and run 'st continue'.`,
		Example: `st move --onto main
st move --onto feature/api`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if onto == "" {
				return fmt.Errorf("--onto is required")
			}

			g, gitRunner, printer, current, err := currentStackBranch()
			if err != nil {
				return err
			}
			if current == g.Root {
				return fmt.Errorf("cannot move the root branch")
			}

			// Cannot move onto self
			if onto == current {
				return fmt.Errorf("cannot move '%s' onto itself", current)
			}

			// Target must be in the stack (root or tracked)
			if onto != g.Root {
				if _, exists := g.GetBranch(onto); !exists {
					return fmt.Errorf("target '%s' is not in the stack", onto)
				}
			}

			descendants := restack.GetDownstreamBranches(g, current)
			if slices.Contains(descendants, onto) {
				return fmt.Errorf("cannot move onto '%s' — would create a cycle", onto)
			}

			if err := ensureLocal(g, gitRunner, printer, append([]string{onto}, descendants...)); err != nil {
				return err
			}

			g.Branches[current].Parent = onto
			if _, err := restackAndReturn(g, gitRunner, printer, append([]string{current}, descendants...)); err != nil {
				return err
			}
			printer.Success("Moved '%s' onto '%s'", current, onto)
			return nil
		},
	}

	cmd.Flags().StringVar(&onto, "onto", "", "New parent `branch`: the trunk or a branch in the stack")

	return cmd
}
