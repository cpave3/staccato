package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func downCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "down",
		Short: "Check out the parent of the current branch",
		Long: `Moves one branch down the stack, towards the trunk. From the bottom branch of
a stack this checks out the trunk.`,
		Example: `st down`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, gitRunner, printer, current, err := currentStackBranch()
			if err != nil {
				return err
			}
			if current == g.Root {
				return fmt.Errorf("already at the bottom of the stack")
			}
			return checkOut(gitRunner, printer, g.Branches[current].Parent)
		},
	}
}
