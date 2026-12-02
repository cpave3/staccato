package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func bottomCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "bottom",
		Short: "Check out the first branch above the trunk",
		Long: `Moves down the current stack to the branch whose parent is the trunk. From the
trunk it checks out the bottom branch of the stack, when there is only one
stack.`,
		Example: `st bottom`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, gitRunner, printer, current, err := currentStackBranch()
			if err != nil {
				return err
			}
			if current == g.Root {
				child, err := onlyChild(g, g.Root)
				if err != nil {
					return err
				}
				if child == "" {
					return fmt.Errorf("no branches in the stack")
				}
				return checkOut(gitRunner, printer, child)
			}

			target := current
			for g.Branches[target].Parent != g.Root {
				parent, exists := g.GetBranch(g.Branches[target].Parent)
				if !exists {
					return fmt.Errorf("branch '%s' is not in the stack", g.Branches[target].Parent)
				}
				target = parent.Name
			}
			if target == current {
				fmt.Println("already at the bottom of the stack")
				return nil
			}
			return checkOut(gitRunner, printer, target)
		},
	}
}
