package main

import (
	"fmt"
	"io"
	"strings"

	stcontext "github.com/cpave3/staccato/pkg/context"
	"github.com/cpave3/staccato/pkg/forge"
	"github.com/cpave3/staccato/pkg/ghstack"
	"github.com/cpave3/staccato/pkg/graph"
	"github.com/cpave3/staccato/pkg/reviews"
	"github.com/spf13/cobra"
)

func ghSyncCmd() *cobra.Command {
	var dryRun bool
	cmd := withArgs(&cobra.Command{
		Use:   "gh-sync [branch]",
		Short: "Make GitHub's stack of pull requests match st's",
		Long: `Compares the stack on GitHub, which the gh-stack extension of the GitHub CLI
manages, with the current branch's stack, or [branch]'s, and makes GitHub's the
same: the same pull requests in the same order, each into its parent. When they
match it changes nothing. Run it after 'st sync' and 'st pr make', or after
moving, inserting or detaching branches.

It changes GitHub's stacks and the bases of pull requests, and nothing else. It
never pushes, rewrites commits, or creates or closes a pull request:

  - Branches above the topmost pull request are skipped. A branch without a
    pull request below one that has one is refused: open it with 'st pr make'.
  - A stack on GitHub is a line. When the stack forks above the branch, name
    the tip to follow. Pull requests of other branches leave the stack, keep
    their base, and are listed.
  - When branches differ from their pull requests, push them with 'st sync' and
    run it again; it exits 1. After a reorder, run it before the push: a pull
    request whose base is now above it is moved to the trunk first, because
    GitHub would otherwise mark it as merged.
  - A pull request with auto-merge on or in the merge queue is refused.

GitHub can only add to the top of a stack, so any other change takes the stack
apart and links it again. If that is interrupted, run the command again. Taking
a stack apart also removes gh-stack's own local record of it.

Needs a GitHub remote named origin, the GitHub CLI (gh), signed in, and its
extension, v0.3.0 or newer: gh extension install github/gh-stack`,
		Example: `st gh-sync
st gh-sync --dry-run
st gh-sync feature/frontend`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			branch := ""
			if len(args) > 0 {
				branch = args[0]
			}
			return ghSync(cmd.OutOrStdout(), cmd.ErrOrStderr(), branch, dryRun)
		},
	}, argDoc{"branch", "A branch of the stack to sync (default: the current branch)"})
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print what would change on GitHub without changing it")
	return cmd
}

func ghSync(out, errOut io.Writer, branch string, dryRun bool) error {
	sc, err := loadStaccatoContext()
	if err != nil {
		return err
	}
	target, err := ghSyncTarget(sc, branch)
	if err != nil {
		return err
	}
	gh, err := ghStackClient(sc, errOut)
	if err != nil {
		return err
	}
	state, err := ghstack.Read(gh, target)
	if err != nil {
		return err
	}
	plan, err := ghstack.MakePlan(target, state)
	if err != nil {
		return err
	}
	printGHPlan(out, sc.Graph, plan)
	switch {
	case len(plan.PRs) == 0:
		fmt.Fprintln(out, "No branch of this stack has an open pull request: run 'st pr make' on each, from the bottom up.")
		return nil
	case plan.Matches():
		fmt.Fprintln(out, "GitHub's stack already matches.")
		return nil
	case dryRun:
		for _, step := range plan.Steps {
			fmt.Fprintf(out, "Would %s\n", describeStep(step, false))
		}
		return plan.Err()
	}
	return applyGHPlan(out, gh, target, plan)
}

// ghSyncTarget is the stack of branch ("" for the current one) as this clone
// has it.
func ghSyncTarget(sc *stcontext.StaccatoContext, branch string) (ghstack.Target, error) {
	if branch == "" {
		if err := requireBranch(sc.Git); err != nil {
			return ghstack.Target{}, err
		}
		branch, _ = sc.Git.GetCurrentBranch()
	}
	target, err := ghstack.TargetOf(sc.Graph, branch)
	if err != nil {
		return ghstack.Target{}, err
	}
	target.IsLocalBranch = sc.Git.LocalBranchExists
	for i, b := range target.Branches {
		// A branch this clone knows only from origin is as it was pushed.
		target.Branches[i].SHA, _ = sc.Git.Run("rev-parse", "--verify", "--quiet", "refs/heads/"+b.Name)
	}
	return target, nil
}

// ghStackClient is GitHub as origin names it, with gh stack installed.
func ghStackClient(sc *stcontext.StaccatoContext, warnings io.Writer) (*ghstack.GH, error) {
	if _, err := forge.Detect(sc.Git); err != nil {
		return nil, err
	}
	url, err := sc.Git.GetRemoteURL("origin")
	if err != nil {
		return nil, fmt.Errorf("failed to get remote URL: %w", err)
	}
	owner, repo, err := reviews.ParseRemoteURL(url)
	if err != nil {
		return nil, err
	}
	gh := &ghstack.GH{Owner: owner, Repo: repo, Dir: sc.RepoPath, Warnings: warnings}
	return gh, gh.Check()
}

func applyGHPlan(out io.Writer, gh *ghstack.GH, target ghstack.Target, plan ghstack.Plan) error {
	err := ghstack.Apply(gh, target, plan, func(step ghstack.Step) {
		fmt.Fprintln(out, describeStep(step, true))
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "GitHub's stack now matches.")
	return nil
}

// printGHPlan says what happens to the branches and pull requests that do not
// become part of GitHub's stack.
func printGHPlan(out io.Writer, g *graph.Graph, plan ghstack.Plan) {
	if len(plan.PRs) > 0 && len(plan.Skipped) > 0 {
		fmt.Fprintf(out, "%s: no open pull request, skipped\n", strings.Join(plan.Skipped, ", "))
	}
	for _, pr := range plan.Leaving {
		fmt.Fprintf(out, "#%d (%s) leaves stack %d and keeps its base %s", pr.Number, pr.Head, pr.Stack, pr.Base)
		if _, tracked := g.GetBranch(pr.Head); tracked {
			fmt.Fprintf(out, "; to stack it, run 'st gh-sync %s'", pr.Head)
		}
		fmt.Fprintln(out)
	}
}

// describeStep says what a step does, or, once done, what it did.
func describeStep(step ghstack.Step, done bool) string {
	names := make([]string, len(step.PRs))
	for i, pr := range step.PRs {
		names[i] = fmt.Sprintf("#%d (%s)", pr.Number, pr.Head)
	}
	prs := strings.Join(names, ", ")
	verb := func(doing, did string) string {
		if done {
			return did
		}
		return doing
	}
	switch step.Kind {
	case ghstack.StepUnstack:
		return fmt.Sprintf("%s stack %d (%s)", verb("unstack", "Unstacked"), step.Stack, prs)
	case ghstack.StepLink:
		return fmt.Sprintf("%s %s into a stack on %s", verb("link", "Linked"), prs, step.Base)
	case ghstack.StepAppend:
		return fmt.Sprintf("%s %s to the top of stack %d", verb("add", "Added"), prs, step.Stack)
	default:
		return fmt.Sprintf("%s the base of %s to %s", verb("change", "Changed"), prs, step.Base)
	}
}
