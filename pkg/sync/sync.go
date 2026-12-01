package sync

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"

	"github.com/cpave3/staccato/pkg/backup"
	stcontext "github.com/cpave3/staccato/pkg/context"
	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/graph"
	"github.com/cpave3/staccato/pkg/restack"
	"github.com/cpave3/staccato/pkg/stackmeta"
)

// Options controls sync behavior.
type Options struct {
	DryRun   bool
	DownOnly bool
	// Progress, when set, is called as each step starts, and for the restack
	// and push steps as each branch starts, so a caller can show how far a
	// long sync has got.
	Progress func(Progress)
}

// Step names a part of a sync that a Progress event announces.
type Step string

// Steps of a sync, in the order they run.
const (
	StepFetch        Step = "fetch"
	StepDetectMerged Step = "detect-merged"
	StepRestack      Step = "restack"
	StepPush         Step = "push"
	StepPushGraph    Step = "push-graph"
)

// Progress announces the step a sync is about to start.
type Progress struct {
	Step Step
	// Branch is the branch about to be restacked or pushed; empty otherwise.
	Branch string
	// Index is Branch's 1-based position among Total. For StepDetectMerged,
	// Total is the number of branches checked and Index is 0.
	Index int
	Total int
}

// Result reports what happened during sync.
type Result struct {
	Fetched                  bool
	TrunkUpdated             bool
	MergedBranches           []string
	PushedBranches           []string
	FailedPushes             []FailedPush
	RestackedCount           int
	Conflicts                bool
	ConflictsAt              string
	RenamedBranches          []Renamed // renamed here as in another clone
	UpdatedBranches          []string  // moved to what another clone published
	TakenOut                 []string  // taken out of their stack in another clone
	Retired                  []string  // gone from origin with nothing of this clone's in them
	PrunedMetadata           []string  // branches whose metadata was removed from origin
	Notices                  []string
	StashedFromBranch        string // non-empty if we stashed uncommitted changes from a merged branch
	DeferredBranchDeletions  []string
	CompletedBranchDeletions []string
}

// FailedPush is a branch, or the shared graph ref, that could not be pushed.
type FailedPush struct {
	Branch string `json:"branch"`
	// Reason is git's line saying why, such as "! [remote rejected] x -> x (…)".
	Reason string `json:"reason"`
}

// pushFailure turns a failed push into a FailedPush for ref.
func pushFailure(ref string, err error) FailedPush {
	var pushErr *git.PushError
	if errors.As(err, &pushErr) {
		return FailedPush{Branch: ref, Reason: pushErr.Reason}
	}
	return FailedPush{Branch: ref, Reason: err.Error()}
}

const pendingCleanupFilename = "pending-branch-cleanup.json"

type pendingCleanup struct {
	Branches []string `json:"branches"`
}

// Run performs the full sync operation: fetch, detect merged, restack, push.
func Run(sc *stcontext.StaccatoContext, opts Options) (*Result, error) {
	g := sc.Graph
	gitRunner := sc.Git

	result := &Result{}
	progress := func(p Progress) {
		if opts.Progress != nil {
			opts.Progress(p)
		}
	}

	hasRemote, _ := gitRunner.HasRemote()
	if !hasRemote {
		return nil, fmt.Errorf("no remote configured")
	}

	originalBranch, _ := gitRunner.GetCurrentBranch()

	// 1. Fetch with prune
	progress(Progress{Step: StepFetch})
	if err := gitRunner.FetchPrune(); err != nil {
		return nil, fmt.Errorf("fetch failed: %w", err)
	}
	result.Fetched = true

	if !opts.DryRun {
		deferred, completed, err := retryPendingCleanup(sc)
		if err != nil {
			return result, err
		}
		result.DeferredBranchDeletions = appendUnique(result.DeferredBranchDeletions, deferred...)
		result.CompletedBranchDeletions = appendUnique(result.CompletedBranchDeletions, completed...)
	}

	// Reconcile shared graph after local cleanup so deleted branches are not
	// revived from stale shared metadata.
	if sc.IsShared() {
		reconcileSharedGraph(g, sc.SharedRef(), gitRunner)
	}

	// Take the stacks other clones published. This follows the shared graph,
	// which leaves out branches this clone does not have.
	report, err := sc.Reconcile()
	if err != nil {
		return result, fmt.Errorf("failed to read the stack metadata: %w", err)
	}
	result.Notices = report.Notices

	// Before the lineage is worked out, so that a branch this clone has under an
	// earlier name is neither pushed under it nor left out.
	originalBranch, lineageOf, err := followRenames(sc, result, originalBranch, opts.DryRun)
	if err != nil {
		return result, err
	}

	trunk := g.Root
	if originalBranch != trunk {
		if _, tracked := g.GetBranch(lineageOf); tracked && !opts.DryRun {
			if _, err := sc.EnsureLocal(restack.GetLineage(g, lineageOf)); err != nil {
				return result, err
			}
		}
	}
	activeLineage := localLineage(sc, lineageOf)
	if originalBranch == trunk && !opts.DryRun {
		// A branch checked out here needs the ones it is stacked on, which may
		// never have been.
		for _, branch := range activeLineage {
			if _, err := sc.EnsureLocal(restack.GetAncestors(g, branch)); err != nil {
				return result, err
			}
		}
		activeLineage = localLineage(sc, originalBranch)
	}

	// Dry-run: report what would happen without making changes
	if opts.DryRun {
		if gitRunner.RemoteBranchExists(trunk) {
			isAnc, err := gitRunner.IsAncestor(trunk, "origin/"+trunk)
			if err == nil && isAnc {
				behindTrunk, _ := gitRunner.IsAncestor("origin/"+trunk, trunk)
				if !behindTrunk {
					result.TrunkUpdated = true
				}
			}
		}

		progress(Progress{Step: StepDetectMerged, Total: countLocal(sc)})
		merged, err := DetectMergedBranches(g, gitRunner, trunk)
		if err != nil {
			return nil, fmt.Errorf("failed to detect merged branches: %w", err)
		}
		result.MergedBranches = merged

		if !opts.DownOnly {
			for _, branch := range activeLineage {
				if branch == trunk {
					continue
				}
				result.PushedBranches = append(result.PushedBranches, branch)
			}
		}

		return result, nil
	}

	// 2. Fast-forward trunk
	if gitRunner.RemoteBranchExists(trunk) {
		trunkBefore, _ := gitRunner.GetCommitSHA(trunk)
		if originalBranch == trunk {
			if err := gitRunner.MergeFFOnly("origin/" + trunk); err == nil {
				trunkAfter, _ := gitRunner.GetCommitSHA(trunk)
				result.TrunkUpdated = trunkAfter != trunkBefore
			}
		} else {
			if err := gitRunner.FastForwardBranch(trunk, "origin/"+trunk); err == nil {
				trunkAfter, _ := gitRunner.GetCommitSHA(trunk)
				result.TrunkUpdated = trunkAfter != trunkBefore
			}
		}
	}

	// Branches another clone moved and this one did not change come first, so
	// that nothing below works on, or pushes, outdated commits.
	updated, blocked, err := sc.TakePublished(activeLineage)
	result.UpdatedBranches = updated
	if err != nil {
		return result, err
	}

	// 3. Detect merged branches
	progress(Progress{Step: StepDetectMerged, Total: countLocal(sc)})
	merged, err := DetectMergedBranches(g, gitRunner, trunk)
	if err != nil {
		return nil, fmt.Errorf("failed to detect merged branches: %w", err)
	}
	result.MergedBranches = merged

	// 4. Remove merged branches
	for _, branch := range merged {
		b, exists := g.GetBranch(branch)
		if !exists {
			continue
		}
		parent := b.Parent
		g.ReparentChildren(branch, parent)
		g.RemoveBranch(branch)

		cur, _ := gitRunner.GetCurrentBranch()
		if cur == branch {
			if hasChanges, _ := gitRunner.HasUncommittedChanges(); hasChanges {
				gitRunner.StashPush(fmt.Sprintf("st-sync: changes from merged branch %s", branch))
				result.StashedFromBranch = branch
			}
			if err := gitRunner.CheckoutBranch(trunk); err != nil {
				return result, fmt.Errorf("failed to checkout trunk '%s': %w", trunk, err)
			}
			originalBranch = trunk
		}
		worktree, checkedOut, worktreeErr := gitRunner.BranchWorktree(branch)
		if worktreeErr != nil {
			return result, fmt.Errorf("failed to inspect worktrees before deleting merged branch '%s': %w", branch, worktreeErr)
		}
		if checkedOut {
			result.DeferredBranchDeletions = appendUnique(result.DeferredBranchDeletions, branch)
			if err := addPendingCleanup(sc.GitDir(), branch); err != nil {
				return result, fmt.Errorf("failed to record deferred branch deletion for '%s' checked out at '%s': %w", branch, worktree, err)
			}
			continue
		}
		if err := gitRunner.DeleteBranch(branch, true); err != nil {
			return result, fmt.Errorf("failed to delete merged branch '%s': %w", branch, err)
		}
	}

	// Another clone removed the metadata, and the merge is not to be seen in the
	// trunk: the branch was amended before it, or not merged but detached.
	var gone []string
	for _, branch := range report.Gone {
		if _, tracked := g.GetBranch(branch); tracked {
			gone = append(gone, branch)
		}
	}
	// Without the branch on origin, and with nothing here that was not
	// published, there is nothing left to stack.
	retired, err := sc.Meta().Retired(gone)
	if err != nil {
		return result, fmt.Errorf("failed to look for branches deleted on origin: %w", err)
	}
	result.Retired = retired
	for _, branch := range retired {
		b, _ := g.GetBranch(branch)
		g.ReparentChildren(branch, b.Parent)
		g.RemoveBranch(branch)
	}
	// Otherwise taking it out of the stack here is the user's decision.
	for _, branch := range gone {
		if _, tracked := g.GetBranch(branch); tracked {
			result.TakenOut = append(result.TakenOut, branch)
		}
	}

	// Merged and deleted on the remote, and not in this clone either.
	orphans, err := sc.Meta().Orphans(trackedNames(g))
	if err != nil {
		return result, fmt.Errorf("failed to look for branches deleted on origin: %w", err)
	}
	for _, branch := range orphans {
		b, _ := g.GetBranch(branch)
		g.ReparentChildren(branch, b.Parent)
		g.RemoveBranch(branch)
	}

	// 5. Save graph if branches were removed
	if len(merged)+len(retired)+len(orphans) > 0 {
		if err := sc.Save(); err != nil {
			return nil, fmt.Errorf("failed to save graph: %w", err)
		}
	}

	// 6. Restack only branches from the lineage that was active when sync began.
	// Snapshotting before cleanup matters when the active branch was merged: using
	// trunk at that point would select every lineage in the graph.
	held := heldBack(g, blocked)
	lineage := make([]string, 0, len(activeLineage))
	for _, branch := range activeLineage {
		if branch == trunk {
			lineage = append(lineage, branch)
			continue
		}
		if _, exists := g.GetBranch(branch); !exists || held[branch] {
			continue
		}
		if missing := missingAncestor(sc, branch); missing != "" {
			result.Notices = append(result.Notices, fmt.Sprintf("%s was not restacked: %s, below it, is not in this clone", branch, missing))
			continue
		}
		lineage = append(lineage, branch)
	}
	// Told whatever becomes of the restack, which may fail for the same reason.
	for _, b := range blocked {
		result.FailedPushes = append(result.FailedPushes, FailedPush{Branch: b.Branch, Reason: b.Reason})
	}
	if len(lineage) > 1 { // more than just root
		backupMgr := backup.NewManager(gitRunner, sc.RepoPath)
		engine := restack.NewEngine(gitRunner, backupMgr)
		engine.Progress = func(branch string, index, total int) {
			progress(Progress{Step: StepRestack, Branch: branch, Index: index, Total: total})
		}
		restackResult, err := engine.RestackLineage(g, originalBranch, lineage)
		if err != nil {
			if restackResult != nil && restackResult.Conflicts {
				result.Conflicts = true
				result.ConflictsAt = restackResult.ConflictsAt
				// Save restack state so `st continue` can resume
				restack.SaveRestackState(sc.Git, &restack.RestackState{
					Lineage: lineage,
				})
				sc.Save()
				return result, fmt.Errorf("conflict during restack at '%s' — resolve the conflicts and run 'st continue'", restackResult.ConflictsAt)
			}
			// Nothing to resolve here, so nothing to stay for.
			gitRunner.CheckoutBranch(originalBranch)
			return result, fmt.Errorf("restack failed: %w", err)
		}
		result.RestackedCount = len(restackResult.Completed)
		sc.Save()
	}

	// 7. Push remaining branches, each with its metadata, then the metadata
	// that changed without a branch to push.
	if !opts.DownOnly {
		// Only what was compared with origin above: a lineage that widened since,
		// to the trunk's, would bring in branches that may be outdated.
		left := map[string]bool{}
		for _, branch := range append(merged, retired...) {
			left[branch] = true
		}
		var toPush []string
		for _, branch := range activeLineage {
			if !left[branch] {
				toPush = append(toPush, branch)
			}
		}
		if err := pushAll(sc, result, toPush, held, blocked, progress); err != nil {
			return result, err
		}
	}

	// 8. Push shared graph ref if in shared mode
	if !opts.DownOnly && sc.IsShared() {
		progress(Progress{Step: StepPushGraph})
		if err := gitRunner.PushRef(sc.SharedRef()); err != nil {
			result.FailedPushes = append(result.FailedPushes, pushFailure(sc.SharedRef(), err))
		}
	}

	// 9. Restore original branch if it still exists
	if originalBranch != "" {
		exists, _ := gitRunner.BranchExists(originalBranch)
		if exists {
			gitRunner.CheckoutBranch(originalBranch)
		}
	}

	return result, nil
}

// localLineage is branch's lineage, as far as this clone has its branches: the
// trunk's lineage is every stack there is, other people's included.
func localLineage(sc *stcontext.StaccatoContext, branch string) []string {
	var local []string
	for _, name := range restack.GetLineage(sc.Graph, branch) {
		if name == sc.Graph.Root || sc.Git.LocalBranchExists(name) {
			local = append(local, name)
		}
	}
	return local
}

// heldBack is the blocked branches and everything stacked on them. Restacking or
// pushing a branch above a blocked one would publish the blocked commits in it.
func heldBack(g *graph.Graph, blocked []stackmeta.Blocked) map[string]bool {
	held := map[string]bool{}
	for _, b := range blocked {
		for _, name := range restack.GetStackBranches(g, b.Branch) {
			held[name] = true
		}
	}
	return held
}

// missingAncestor is the branch below branch that this clone does not have, or
// "". A clone of a single branch cannot create it.
func missingAncestor(sc *stcontext.StaccatoContext, branch string) string {
	for _, name := range restack.GetAncestors(sc.Graph, branch) {
		if !sc.Git.LocalBranchExists(name) {
			return name
		}
	}
	return ""
}

// countLocal is how many branches of the graph this clone has.
func countLocal(sc *stcontext.StaccatoContext) int {
	n := 0
	for name := range sc.Graph.Branches {
		if sc.Git.LocalBranchExists(name) {
			n++
		}
	}
	return n
}

func trackedNames(g *graph.Graph) []string {
	names := make([]string, 0, len(g.Branches))
	for name := range g.Branches {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// pushAll pushes the branches of lineage with their metadata, announcing each to
// progress, then whatever metadata is left to publish or remove.
func pushAll(sc *stcontext.StaccatoContext, result *Result, lineage []string, held map[string]bool, blocked []stackmeta.Blocked, progress func(Progress)) error {
	reported := map[string]bool{}
	for _, b := range blocked {
		reported[b.Branch] = true
	}
	skip := maps.Clone(held) // whose metadata is not pushed on its own either
	started, total := 0, 0
	for _, branch := range lineage {
		if branch != sc.Graph.Root && !held[branch] {
			total++
		}
	}
	for _, branch := range lineage {
		if branch == sc.Graph.Root {
			continue
		}
		if held[branch] {
			here, _ := sc.Git.GetCommitSHA("refs/heads/" + branch)
			there, _ := sc.Git.GetCommitSHA("refs/remotes/origin/" + branch)
			if !reported[branch] && here != there {
				result.FailedPushes = append(result.FailedPushes, FailedPush{Branch: branch, Reason: "held back, because a branch below it could not be pushed"})
			}
			continue
		}
		started++
		progress(Progress{Step: StepPush, Branch: branch, Index: started, Total: total})
		metaErr, err := sc.Meta().PushBranch(branch, true)
		if err != nil {
			result.FailedPushes = append(result.FailedPushes, pushFailure(branch, err))
			continue
		}
		result.PushedBranches = append(result.PushedBranches, branch)
		var unplaced *stackmeta.Unplaced
		if metaErr != nil && !errors.As(metaErr, &unplaced) { // else PushPending tells, if it still is
			skip[branch] = true
			result.FailedPushes = append(result.FailedPushes, pushFailure(stackmeta.RefPrefix+branch, metaErr))
		}
	}
	_, removed, failures, err := sc.Meta().PushPending(skip)
	if err != nil {
		return err
	}
	result.PrunedMetadata = removed
	for _, f := range failures {
		var unplaced *stackmeta.Unplaced
		if errors.As(f.Err, &unplaced) {
			result.Notices = append(result.Notices, unplaced.Error())
			continue
		}
		result.FailedPushes = append(result.FailedPushes, pushFailure(stackmeta.RefPrefix+f.Branch, f.Err))
	}
	return nil
}

func appendUnique(values []string, additions ...string) []string {
	seen := make(map[string]bool, len(values)+len(additions))
	for _, value := range values {
		seen[value] = true
	}
	for _, addition := range additions {
		if !seen[addition] {
			values = append(values, addition)
			seen[addition] = true
		}
	}
	return values
}

func pendingCleanupPath(gitDir string) string {
	return filepath.Join(gitDir, "stack", pendingCleanupFilename)
}

func loadPendingCleanup(gitDir string) ([]string, error) {
	data, err := os.ReadFile(pendingCleanupPath(gitDir))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var state pendingCleanup
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}
	return state.Branches, nil
}

func savePendingCleanup(gitDir string, branches []string) error {
	path := pendingCleanupPath(gitDir)
	if len(branches) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	sort.Strings(branches)
	data, err := json.MarshalIndent(pendingCleanup{Branches: branches}, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func addPendingCleanup(gitDir, branch string) error {
	branches, err := loadPendingCleanup(gitDir)
	if err != nil {
		return err
	}
	for _, pending := range branches {
		if pending == branch {
			return nil
		}
	}
	return savePendingCleanup(gitDir, append(branches, branch))
}

func retryPendingCleanup(sc *stcontext.StaccatoContext) ([]string, []string, error) {
	pending, err := loadPendingCleanup(sc.GitDir())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load pending branch cleanup: %w", err)
	}

	var deferred []string
	var completed []string
	for _, branch := range pending {
		exists, err := sc.Git.BranchExists(branch)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to inspect pending branch '%s': %w", branch, err)
		}
		if !exists {
			completed = append(completed, branch)
			continue
		}
		_, checkedOut, err := sc.Git.BranchWorktree(branch)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to inspect worktrees for pending branch '%s': %w", branch, err)
		}
		if checkedOut {
			deferred = append(deferred, branch)
			continue
		}
		if err := sc.Git.DeleteBranch(branch, true); err != nil {
			return nil, nil, fmt.Errorf("failed to delete pending merged branch '%s': %w", branch, err)
		}
		completed = append(completed, branch)
	}
	if err := savePendingCleanup(sc.GitDir(), deferred); err != nil {
		return nil, nil, fmt.Errorf("failed to save pending branch cleanup: %w", err)
	}
	return deferred, completed, nil
}

// DetectMergedBranches returns branch names that have been merged into trunk.
func DetectMergedBranches(g *graph.Graph, gitRunner *git.Runner, trunk string) ([]string, error) {
	sorted, err := restack.TopologicalSort(g, trunk)
	if err != nil {
		return nil, err
	}

	var merged []string
	for _, branch := range sorted {
		b, exists := g.GetBranch(branch)
		if !exists || !gitRunner.LocalBranchExists(branch) {
			continue
		}

		actualHead, err := gitRunner.GetCommitSHA(branch)
		if err == nil && actualHead == b.BaseSHA {
			continue
		}

		isMerged := false

		isAnc, err := gitRunner.IsAncestor(branch, "origin/"+trunk)
		if err == nil && isAnc {
			isMerged = true
		}

		if !isMerged && !gitRunner.RemoteBranchExists(branch) {
			noChanges, err := gitRunner.MergeAddsNoChanges("origin/"+trunk, branch)
			if err == nil && noChanges {
				isMerged = true
			}
		}

		if isMerged {
			merged = append(merged, branch)
		}
	}
	return merged, nil
}

// reconcileSharedGraph merges the fetched remote graph with the local graph.
// Uses version-based merge: higher version is base, union-add from lower.
func reconcileSharedGraph(g *graph.Graph, ref string, gitRunner *git.Runner) {
	remoteData, err := gitRunner.ReadBlobRef(ref)
	if err != nil {
		return
	}
	var remoteGraph graph.Graph
	if json.Unmarshal(remoteData, &remoteGraph) != nil {
		return
	}
	if remoteGraph.Branches == nil {
		remoteGraph.Branches = make(map[string]*graph.Branch)
	}

	reconciled := ReconcileGraphs(g, &remoteGraph, gitRunner)

	g.Root = reconciled.Root
	g.Branches = reconciled.Branches
	g.Renamed = reconciled.Renamed
	g.Version = reconciled.Version
}

// ReconcileGraphs merges two graphs from the same user (different machines).
// The higher-versioned graph is the base; branches from the lower-versioned
// graph are union-added if they exist as local git branches.
func ReconcileGraphs(local *graph.Graph, remote *graph.Graph, gitRunner *git.Runner) *graph.Graph {
	// Determine which graph is the base (higher version = more recent).
	base, other := local, remote
	if remote.Version > local.Version {
		base, other = remote, local
	}

	result := &graph.Graph{
		Version:  base.Version,
		Root:     base.Root,
		Branches: make(map[string]*graph.Branch),
		Renamed:  maps.Clone(base.Renamed),
	}

	// Start with all base branches that still exist locally.
	for name, branch := range base.Branches {
		if exists, _ := gitRunner.BranchExists(name); exists {
			result.Branches[name] = &graph.Branch{
				Name:    branch.Name,
				Parent:  branch.Parent,
				BaseSHA: branch.BaseSHA,
				HeadSHA: branch.HeadSHA,
			}
		}
	}

	// Union-add branches from the other graph that aren't in the base.
	for name, branch := range other.Branches {
		if _, inBase := result.Branches[name]; inBase {
			continue // base version wins
		}
		if exists, _ := gitRunner.BranchExists(name); exists {
			result.Branches[name] = &graph.Branch{
				Name:    branch.Name,
				Parent:  branch.Parent,
				BaseSHA: branch.BaseSHA,
				HeadSHA: branch.HeadSHA,
			}
		}
	}

	return result
}
