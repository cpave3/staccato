package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func upCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "up",
		Short: "Check out the child of the current branch",
		Long: `Moves one branch up the stack, away from the trunk. When the current branch
has several children it lists them and stops: check one out with
'git checkout <branch>'.`,
		Example: `st up`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, gitRunner, printer, current, err := currentStackBranch()
			if err != nil {
				return err
			}
			child, err := onlyChild(g, current)
			if err != nil {
				return err
			}
			if child == "" {
				return fmt.Errorf("already at the tip of the stack")
			}
			return checkOut(gitRunner, printer, child)
		},
	}
}
