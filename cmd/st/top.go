package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func topCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "top",
		Short: "Check out the tip of the current stack",
		Long: `Follows the stack upwards from the current branch to the branch that has no
children. Where a branch on the way has several children it lists them and
stops.`,
		Example: `st top`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, gitRunner, printer, current, err := currentStackBranch()
			if err != nil {
				return err
			}
			at := current
			for {
				child, err := onlyChild(g, at)
				if err != nil {
					return err
				}
				if child == "" {
					break
				}
				at = child
			}
			if at == current {
				fmt.Println("already at the top of the stack")
				return nil
			}
			return checkOut(gitRunner, printer, at)
		},
	}
}
