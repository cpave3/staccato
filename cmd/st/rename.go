package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/cpave3/staccato/pkg/backup"
	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/graph"
	"github.com/cpave3/staccato/pkg/hooks"
	"github.com/cpave3/staccato/pkg/output"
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
renames its own at its next 'st sync', once this one has synced; a tag of the
new name there stops that sync. With an earlier st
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
			oldName, newName, err := renameNames(gitRunner, args)
			if err != nil {
				return err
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
			if err := renameBranch(g, gitRunner, repoPath, oldName, newName); err != nil {
				return err
			}
			carryOverRename(gitRunner, printer, repoPath, oldName, newName)
			printRename(g, gitRunner, printer, oldName, newName)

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

// renameNames is the branch to rename, by default the current one, and its new
// name.
func renameNames(r *git.Runner, args []string) (oldName, newName string, err error) {
	if len(args) == 2 {
		return args[0], args[1], nil
	}
	if err := requireBranch(r); err != nil {
		return "", "", err
	}
	oldName, err = r.GetCurrentBranch()
	return oldName, args[0], err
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
	if err := checkNewName(g, oldName, newName); err != nil {
		return err
	}
	if err := checkNameIsFree(g, r, oldName, newName); err != nil {
		return err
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

// checkNewName refuses a name that no branch, or not this one, can be given.
func checkNewName(g *graph.Graph, oldName, newName string) error {
	switch {
	case stackmeta.CheckBranchName(newName) != nil:
		return fmt.Errorf("'%s' is not a valid branch name", newName)
	case newName == oldName:
		return fmt.Errorf("branch is already named '%s'", newName)
	case newName == g.Root:
		return fmt.Errorf("'%s' is the trunk", newName)
	}
	return nil
}

// checkNameIsFree refuses a name that is taken, here or on origin as last
// fetched.
func checkNameIsFree(g *graph.Graph, r *git.Runner, oldName, newName string) error {
	here := r.LocalBranchExists(newName)
	if here && !r.LocalBranchExists(oldName) {
		return fmt.Errorf("branch '%s' is not in this clone, and '%s' already exists (renamed with git? run 'git branch -m %s %s', then 'st rename %s %s')", oldName, newName, newName, oldName, oldName, newName)
	}
	// A push would overwrite a branch that only origin has.
	if onOrigin := r.RemoteBranchExists(newName) || r.RefExists(stackmeta.TrackingPrefix+newName); onOrigin && !here {
		return fmt.Errorf("branch '%s' already exists on origin", newName)
	}
	_, tracked := g.GetBranch(newName)
	if exists, _ := r.BranchExists(newName); exists || tracked {
		return fmt.Errorf("branch '%s' already exists", newName)
	}
	return nil
}

// renameBranch renames the git branch and its record in the graph, or neither.
func renameBranch(g *graph.Graph, r *git.Runner, repoPath, oldName, newName string) error {
	if err := r.RenameBranch(oldName, newName); err != nil {
		return fmt.Errorf("failed to rename '%s': %w", oldName, err)
	}
	err := g.RenameBranch(oldName, newName)
	if err == nil {
		// Other clones can know the branch by the old name.
		if r.RefExists(stackmeta.TrackingPrefix + oldName) {
			g.RecordRename(oldName, newName)
		}
		err = saveContext(g, repoPath, r)
	}
	if err == nil {
		return nil
	}
	if undoErr := r.RenameBranch(newName, oldName); undoErr != nil {
		return fmt.Errorf("failed to save graph: %w (and to take the rename back: %v)", err, undoErr)
	}
	return fmt.Errorf("failed to save graph: %w", err)
}

// carryOverRename brings what else goes by the branch's name in line. The
// rename stands without it.
func carryOverRename(r *git.Runner, printer *output.Printer, repoPath, oldName, newName string) {
	// git gives the new name the old one's upstream, so that 'git push' and
	// 'git pull' would go to the old branch.
	if r.Tracks(newName, "origin", oldName) {
		if err := r.UnsetUpstream(newName); err != nil {
			printer.Warning("'%s' still tracks 'origin/%s': %v", newName, oldName, err)
		}
	}
	// st restore and st abort find them by the branch's name.
	if err := backup.NewManager(r, repoPath).RenameBackups(oldName, newName); err != nil {
		printer.Warning("some automatic backups keep the name '%s': %v", oldName, err)
	}
}

// printRename tells what was renamed, and what on origin was not.
func printRename(g *graph.Graph, r *git.Runner, printer *output.Printer, oldName, newName string) {
	var names []string
	for _, child := range g.GetChildren(newName) {
		names = append(names, child.Name)
	}
	sort.Strings(names)
	children := strings.Join(names, ", ")

	printer.Success("Renamed '%s' to '%s'", oldName, newName)
	if children != "" {
		printer.Println("  Children now on '%s': %s", newName, children)
	}
	if !r.RemoteBranchExists(oldName) {
		return
	}
	printer.Println("  '%s' is still on origin. It, and a pull request from it if there is one, keep the old name.", oldName)
	printer.Println("  To move to the new name: run 'st sync' and then 'st pr make' on '%s',", newName)
	if children != "" {
		printer.Println("  point the pull requests of %s at it ('gh pr edit <number> --base %s'),", children, newName)
	}
	printer.Println("  then close the old pull request and delete '%s' on origin.", oldName)
}
