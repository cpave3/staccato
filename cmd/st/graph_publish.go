package main

import (
	"fmt"

	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/stackmeta"
	"github.com/spf13/cobra"
)

func graphPublishCmd() *cobra.Command {
	var off, global bool
	cmd := &cobra.Command{
		Use:   "publish",
		Short: "Let clones have each other's stacks through origin",
		Long: `Lets this clone publish its stacks to origin, and take the stacks that other
clones publish. Until this is run, st keeps stacks in the clone they were built
in. Clones that have not run it neither publish nor take any.

Sets staccato.publish in the clone's git configuration. It then writes each
stacked branch's place in its stack to refs/staccato/meta/<branch>, has
'git fetch' bring origin's such refs, and fetches them once. From then on:

  - 'st sync' and 'st pr make' push a branch together with its metadata ref.
    That includes the stacks the clone has already
  - a fetch brings the stacks of other clones, their moves and their detaches
  - 'st sync' and 'st restack' move a branch to what another clone pushed if
    it has no work of this one, and 'st sync' does not push one changed in both
  - 'st detach' and 'st delete' reach origin at the next 'st sync'

With --global it sets the git configuration of all your clones, present and
future, instead. A clone's own setting counts for more.

--off goes back to keeping stacks in the clone. The branches and the graph stay
as they are, and so does what is on origin; turned on again, what was changed
meanwhile is published.`,
		Example: `st graph publish
st graph publish --global
st graph publish --off`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			r := git.NewRunner("")
			_, err := r.Run("rev-parse", "--show-toplevel")
			inRepo := err == nil
			if !inRepo && !global {
				return fmt.Errorf("not a git repository; to set it for all your clones, use --global")
			}
			scope, value := "--local", "true"
			if global {
				scope = "--global"
			}
			if off {
				value = "false"
			}
			if _, err := r.Run("config", scope, stackmeta.Setting, value); err != nil {
				return err
			}
			if global {
				if off {
					fmt.Println("Clones keep their stacks to themselves, unless set otherwise in one")
				} else {
					fmt.Println("All your clones publish their stacks to origin, unless set otherwise in one")
				}
			}
			if !inRepo {
				return nil
			}

			// Sets the clone up, and publishes the stacks it has to its own refs.
			sc, err := loadStaccatoContext()
			if err != nil {
				return err
			}
			enabled := stackmeta.Enabled(sc.Git)
			if !enabled {
				if err := sc.Meta().Teardown(); err != nil {
					return err
				}
			}
			switch {
			case enabled && global && off:
				fmt.Println("This clone still publishes its stacks, by its own setting; to change that, run 'st graph publish --off'")
			case enabled:
				fmt.Println("This clone publishes its stacks at the next 'st sync', and takes those of other clones")
			case global && !off:
				fmt.Println("This clone still keeps its stacks to itself, by its own setting; to change that, run 'st graph publish'")
			default:
				fmt.Println("This clone keeps its stacks to itself")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&off, "off", false, "Keep stacks in the clone they were built in")
	cmd.Flags().BoolVar(&global, "global", false, "Set it for all your clones")
	return cmd
}
