package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	stcontext "github.com/cpave3/staccato/pkg/context"
	"github.com/cpave3/staccato/pkg/forge"
	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/graph"
	"github.com/cpave3/staccato/pkg/restack"
	"github.com/cpave3/staccato/pkg/stackmeta"
)

// repairFromPRs adds to the graph the stacks that open pull requests form and
// the graph does not have, and pushes their metadata.
func repairFromPRs(out io.Writer, dryRun bool) error {
	sc, err := loadStaccatoContext()
	if err != nil {
		return err
	}
	if !stackmeta.Enabled(sc.Git) {
		return fmt.Errorf("this clone does not publish its stacks; to let it, run 'st graph publish'")
	}
	f, err := forge.Detect(sc.Git)
	if err != nil {
		return err
	}
	if err := sc.Git.Fetch(); err != nil {
		return fmt.Errorf("fetch failed: %w", err)
	}
	if _, err := sc.Reconcile(); err != nil {
		return err
	}
	prs, err := f.OpenPRs()
	if err != nil {
		return err
	}

	g := sc.Graph
	if len(g.Branches) == 0 {
		g.Root = defaultBranch(sc.Git, g.Root)
	}
	found := chainsFromPRs(g, sc.Git, prs)
	for _, problem := range found.problems {
		fmt.Fprintln(out, problem)
	}
	if len(found.added) == 0 {
		fmt.Fprintln(out, "Nothing to repair.")
		return nil
	}
	for _, name := range found.added {
		fmt.Fprintf(out, "%s: stacked on %s\n", name, g.Branches[name].Parent)
	}
	if dryRun {
		return nil
	}
	if err := sc.Save(); err != nil {
		return fmt.Errorf("failed to save graph: %w", err)
	}
	return pushWithAncestry(sc, found.added)
}

// defaultBranch is the branch origin's HEAD points at, or fallback when this
// clone does not know it.
func defaultBranch(r *git.Runner, fallback string) string {
	ref, err := r.Run("symbolic-ref", "-q", "refs/remotes/origin/HEAD")
	if err != nil {
		return fallback
	}
	return strings.TrimPrefix(ref, "refs/remotes/origin/")
}

// chains is what chainsFromPRs made of the pull requests.
type chains struct {
	// added are the branches put into the graph, parents first.
	added []string
	// problems say why a pull request of a chain was left out.
	problems []string
}

// chainsFromPRs puts into g every branch whose pull request is based on
// another's, and the branches below it, parents before children.
func chainsFromPRs(g *graph.Graph, r *git.Runner, prs []forge.OpenPR) chains {
	var c chains
	base := map[string]string{}
	stacked := map[string]bool{}
	sort.Slice(prs, func(i, j int) bool { return prs[i].Number < prs[j].Number })
	for _, pr := range prs {
		if pr.Fork || stackmeta.CheckBranchName(pr.Head) != nil || stackmeta.CheckBranchName(pr.Base) != nil {
			continue
		}
		// With two pull requests from one branch, the older one counts.
		if _, taken := base[pr.Head]; !taken && pr.Head != g.Root {
			base[pr.Head] = pr.Base
		}
	}
	for head, b := range base {
		_, based := base[b]
		_, tracked := g.Branches[b]
		if based || tracked {
			stacked[head] = true
			if based {
				stacked[b] = true
			}
		}
	}

	left := map[string]bool{}
	for head := range stacked {
		if b, tracked := g.Branches[head]; !tracked {
			left[head] = true
		} else if b.Parent != base[head] {
			c.problems = append(c.problems, fmt.Sprintf("%s: its pull request is into %s, but it is stacked on %s; left as it is", head, base[head], b.Parent))
		}
	}
	sort.Strings(c.problems)
	for progress := true; progress; {
		progress = false
		for _, head := range sortedNames(left) {
			parent := base[head]
			if _, tracked := g.Branches[parent]; !tracked && parent != g.Root {
				continue
			}
			delete(left, head)
			progress = true
			if err := addFromRemote(g, r, head, parent); err != nil {
				c.problems = append(c.problems, fmt.Sprintf("%s: left out: %v", head, err))
				continue
			}
			c.added = append(c.added, head)
		}
	}
	for _, head := range sortedNames(left) {
		c.problems = append(c.problems, fmt.Sprintf("%s: left out: its base %s is neither the trunk (%s) nor in a stack", head, base[head], g.Root))
	}
	return c
}

// addFromRemote adds head to g, stacked on parent as they are on origin.
func addFromRemote(g *graph.Graph, r *git.Runner, head, parent string) error {
	tip, err := r.Run("rev-parse", "--verify", "-q", "refs/remotes/origin/"+head)
	if err != nil {
		return fmt.Errorf("origin/%s is not in this clone", head)
	}
	forkPoint, err := r.GetMergeBase("refs/remotes/origin/"+parent, tip)
	if err != nil {
		return fmt.Errorf("it has no commit in common with origin/%s", parent)
	}
	g.AddBranch(head, parent, forkPoint, tip)
	return nil
}

// pushWithAncestry pushes the metadata of the named branches, and of the
// branches below them: a stack is of no use to another clone without its
// bottom. A branch below that this clone changed is left to 'st sync'.
func pushWithAncestry(sc *stcontext.StaccatoContext, names []string) error {
	return pushMetadata(sc, names, true)
}

// pushAncestry is pushWithAncestry without the named branch itself.
func pushAncestry(sc *stcontext.StaccatoContext, name string) error {
	return pushMetadata(sc, []string{name}, false)
}

func pushMetadata(sc *stcontext.StaccatoContext, names []string, withNames bool) error {
	push := map[string]bool{}
	var ordered []string // parents first
	add := func(name string) {
		if !push[name] && name != sc.Graph.Root {
			push[name] = true
			ordered = append(ordered, name)
		}
	}
	for _, name := range names {
		for _, below := range restack.GetAncestors(sc.Graph, name) {
			here, err := sc.Git.Run("rev-parse", "--verify", "-q", "refs/heads/"+below)
			there, _ := sc.Git.Run("rev-parse", "--verify", "-q", "refs/remotes/origin/"+below)
			if below != name && there != "" && (err != nil || here == there) {
				add(below)
			}
		}
		if withNames {
			add(name)
		}
	}
	var failed []string
	for _, name := range ordered {
		if err := sc.Meta().PushMetadata(name); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to push the metadata of %s: %v\n", name, err)
			failed = append(failed, name)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d push(es) failed: %s", len(failed), strings.Join(failed, ", "))
	}
	return nil
}

func sortedNames(set map[string]bool) []string {
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
