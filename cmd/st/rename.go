package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/cpave3/staccato/pkg/backup"
	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/graph"
	"github.com/cpave3/staccato/pkg/hooks"
	"github.com/cpave3/staccato/pkg/restack"
	"github.com/cpave3/staccato/pkg/stackmeta"
	"github.com/spf13/cobra"
)

func renameCmd() *cobra.Command {
	return withArgs(&cobra.Command{
		Use:   "rename [branch] <new-name>",
		Short: "Rename a branch and keep its place in the stack",
		Long: `Renames a branch of the stack, the git branch and st's record of it alike; without
[branch], the current branch. Its parent, its children, its base and its
commits stay as they are, so nothing has to be restacked. Its automatic backups
come along. A branch checked out in another worktree is renamed there.

The new name must not be taken by a branch, here or on origin as last fetched,
nor by a tag. A branch whose restack is stopped on a conflict is not renamed:
run 'st continue' or 'st abort' first.

st rename does not use the network. What was pushed under the old name, the
branch and a pull request from it, stays on origin; st rename says so, and how
to move to the new name. Until the old branch is deleted there, the branch cannot
be given its old name back.

If stacks are published ('st graph publish'), another clone that has the branch
renames its own at its next 'st sync', once this one has synced. With an earlier st
it keeps both names, until 'st detach' of the old one. A graph shared between
machines ('st graph share') does not rename the other machine's branch: run
'git branch -m' there before its next 'st sync'.`,
		Example: `st rename feature/api-v2
st rename feature/old feature/new`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			g, gitRunner, printer, repoPath, err := getContext()
			if err != nil {
				return err
			}

			newName := args[len(args)-1]
			oldName := args[0]
			if len(args) == 1 {
				if err := requireBranch(gitRunner); err != nil {
					return err
				}
				oldName, _ = gitRunner.GetCurrentBranch()
			}

			if err := checkRename(g, gitRunner, oldName, newName); err != nil {
				return err
			}
			if err := ensureLocal(g, gitRunner, printer, []string{oldName}); err != nil {
				return err
			}
			if !gitRunner.LocalBranchExists(oldName) {
				return fmt.Errorf("branch '%s' is not in this clone", oldName)
			}

			var children []string
			for _, child := range g.GetChildren(oldName) {
				children = append(children, child.Name)
			}
			sort.Strings(children)

			if err := gitRunner.RenameBranch(oldName, newName); err != nil {
				return fmt.Errorf("failed to rename '%s': %w", oldName, err)
			}
			if err := g.RenameBranch(oldName, newName); err != nil {
				return err
			}
			// Other clones can know the branch by the old name.
			if gitRunner.RefExists(stackmeta.TrackingPrefix + oldName) {
				g.RecordRename(oldName, newName)
			}
			if err := saveContext(g, repoPath, gitRunner); err != nil {
				if undoErr := gitRunner.RenameBranch(newName, oldName); undoErr != nil {
					return fmt.Errorf("failed to save graph: %w (and to take the rename back: %v)", err, undoErr)
				}
				return fmt.Errorf("failed to save graph: %w", err)
			}

			// git gives the new name the old one's upstream, so that 'git push'
			// and 'git pull' would go to the old branch.
			if gitRunner.Tracks(newName, "origin", oldName) {
				if err := gitRunner.UnsetUpstream(newName); err != nil {
					printer.Warning("'%s' still tracks 'origin/%s': %v", newName, oldName, err)
				}
			}

			// st restore and st abort find them by the branch's name.
			if err := backup.NewManager(gitRunner, repoPath).RenameBackups(oldName, newName); err != nil {
				printer.Warning("some automatic backups keep the name '%s': %v", oldName, err)
			}

			printer.Success("Renamed '%s' to '%s'", oldName, newName)
			childList := strings.Join(children, ", ")
			if len(children) > 0 {
				printer.Println("  Children now on '%s': %s", newName, childList)
			}
			if gitRunner.RemoteBranchExists(oldName) {
				printer.Println("  '%s' is still on origin. It, and a pull request from it if there is one, keep the old name.", oldName)
				printer.Println("  To move to the new name: run 'st sync' and then 'st pr make' on '%s',", newName)
				if len(children) > 0 {
					printer.Println("  point the pull requests of %s at it ('gh pr edit <number> --base %s'),", childList, newName)
				}
				printer.Println("  then close the old pull request and delete '%s' on origin.", oldName)
			}

			hooks.NewRunner(repoPath).Fire(hooks.Context{
				Event:    hooks.PostBranchRename,
				RepoPath: repoPath,
				Branch:   newName,
				Data:     map[string]any{"old_name": oldName, "parent": g.Branches[newName].Parent},
			})
			return nil
		},
	}, argDoc{"branch", "Branch to rename (default: the current branch)"},
		argDoc{"new-name", "Name to give it"})
}

// checkRename refuses a rename of oldName to newName that could not be made or
// would get in the way of another branch. It changes nothing.
func checkRename(g *graph.Graph, r *git.Runner, oldName, newName string) error {
	if oldName == g.Root {
		return fmt.Errorf("cannot rename the root branch '%s'", oldName)
	}
	if _, tracked := g.GetBranch(oldName); !tracked {
		return fmt.Errorf("branch '%s' is not in the stack — to rename it, use 'git branch -m'", oldName)
	}
	if stackmeta.CheckBranchName(newName) != nil {
		return fmt.Errorf("'%s' is not a valid branch name", newName)
	}
	if newName == oldName {
		return fmt.Errorf("branch is already named '%s'", newName)
	}
	if newName == g.Root {
		return fmt.Errorf("'%s' is the trunk", newName)
	}
	if !r.LocalBranchExists(oldName) && r.LocalBranchExists(newName) {
		return fmt.Errorf("branch '%s' is not in this clone, and '%s' already exists (renamed with git? run 'git branch -m %s %s', then 'st rename %s %s')", oldName, newName, newName, oldName, oldName, newName)
	}
	// A push would overwrite a branch that only origin has.
	if !r.LocalBranchExists(newName) && (r.RemoteBranchExists(newName) || r.RefExists(stackmeta.TrackingPrefix+newName)) {
		return fmt.Errorf("branch '%s' already exists on origin", newName)
	}
	_, tracked := g.GetBranch(newName)
	if exists, _ := r.BranchExists(newName); exists || tracked {
		return fmt.Errorf("branch '%s' already exists", newName)
	}
	// st continue and st abort know the branches by name.
	stopped, err := restack.StoppedRestack(r, oldName)
	if err != nil {
		return fmt.Errorf("failed to look for a stopped restack: %w", err)
	}
	if stopped != "" {
		return fmt.Errorf("a restack of '%s' is stopped on a conflict at %s — run 'st continue' or 'st abort' there first", oldName, stopped)
	}
	return nil
}
