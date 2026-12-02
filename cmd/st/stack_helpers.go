package main

import (
	"fmt"
	"strings"

	"github.com/cpave3/staccato/pkg/backup"
	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/graph"
	"github.com/cpave3/staccato/pkg/output"
	"github.com/cpave3/staccato/pkg/restack"
)

// currentStackBranch loads the stack and the checked-out branch, which has to
// be the trunk or a branch in the stack.
func currentStackBranch() (*graph.Graph, *git.Runner, *output.Printer, string, error) {
	g, gitRunner, printer, _, err := getContext()
	if err != nil {
		return nil, nil, nil, "", err
	}
	current, err := gitRunner.GetCurrentBranch()
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("failed to get current branch: %w", err)
	}
	if current != g.Root {
		if _, exists := g.GetBranch(current); !exists {
			return nil, nil, nil, "", fmt.Errorf("branch '%s' is not in the stack", current)
		}
	}
	return g, gitRunner, printer, current, nil
}

// checkOut checks out branch and says so.
func checkOut(gitRunner *git.Runner, printer *output.Printer, branch string) error {
	if err := gitRunner.CheckoutBranch(branch); err != nil {
		return fmt.Errorf("failed to checkout: %w", err)
	}
	printer.Success("Checked out '%s'", branch)
	return nil
}

// onlyChild returns the child of branch, or "" when it has none. Several
// children are an error that names them, since there is no way up to choose.
func onlyChild(g *graph.Graph, branch string) (string, error) {
	children := g.ChildNames(branch)
	switch len(children) {
	case 0:
		return "", nil
	case 1:
		return children[0], nil
	default:
		return "", fmt.Errorf("multiple children at '%s': %s — use 'st switch' to select", branch, strings.Join(children, ", "))
	}
}

// stopOnConflict reports a restack that stopped on a conflict and returns the
// error that ends the command; nil when result did not stop on one.
func stopOnConflict(gitRunner *git.Runner, printer *output.Printer, result *restack.Result, lineage []string) error {
	if result == nil || !result.Conflicts {
		return nil
	}
	printer.ConflictDetected(result.ConflictsAt)
	return restack.StopAtConflict(gitRunner, result.ConflictsAt, lineage)
}

// restackAndReturn restacks branches (the first one and those above it),
// saves the graph, and checks the first branch out again. It returns the
// number of branches restacked.
func restackAndReturn(g *graph.Graph, gitRunner *git.Runner, printer *output.Printer, branches []string) (int, error) {
	repoPath := gitRunner.RepoPath()
	backupMgr := backup.NewManager(gitRunner, repoPath)
	result, restackErr := restack.NewEngine(gitRunner, backupMgr).RestackLineage(g, branches)

	if err := saveContext(g, repoPath, gitRunner); err != nil {
		return 0, fmt.Errorf("failed to save graph: %w", err)
	}
	if restackErr != nil {
		if err := stopOnConflict(gitRunner, printer, result, branches); err != nil {
			return 0, err
		}
		return 0, fmt.Errorf("restack failed: %w", restackErr)
	}
	if len(result.Backups) > 0 {
		backupMgr.CleanupStackBackups(branches)
	}
	if err := gitRunner.CheckoutBranch(branches[0]); err != nil {
		return 0, fmt.Errorf("failed to checkout '%s': %w", branches[0], err)
	}
	return len(result.Completed), nil
}
