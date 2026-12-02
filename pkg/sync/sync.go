package sync

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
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
	if hasRemote, _ := sc.Git.HasRemote(); !hasRemote {
		return nil, fmt.Errorf("no remote configured")
	}
	run := &syncRun{sc: sc, g: sc.Graph, git: sc.Git, opts: opts, result: &Result{}}
	run.original, _ = sc.Git.GetCurrentBranch()
	result := run.result

	run.progress(Progress{Step: StepFetch})
	if err := run.git.FetchPrune(); err != nil {
		return nil, fmt.Errorf("fetch failed: %w", err)
	}
	result.Fetched = true

	report, err := run.reconcile()
	if err != nil {
		return result, err
	}
	// Before the lineage is worked out, so that a branch this clone has under an
	// earlier name is neither pushed under it nor left out.
	if run.original, run.lineageOf, err = followRenames(sc, result, run.original, opts.DryRun); err != nil {
		return result, err
	}
	active, err := run.activeLineage()
	if err != nil {
		return result, err
	}
	if opts.DryRun {
		return run.dryRun(active)
	}

	run.fastForwardTrunk()

	// Branches another clone moved and this one did not change come first, so
	// that nothing below works on, or pushes, outdated commits.
	updated, blocked, err := sc.TakePublished(active)
	result.UpdatedBranches = updated
	if err != nil {
		return result, err
	}

	merged, err := run.detectMerged()
	if err != nil {
		return nil, err
	}
	if err := run.removeMerged(merged); err != nil {
		return result, err
	}
	retired, err := run.dropGoneOnOrigin(report.Gone)
	if err != nil {
		return result, err
	}
	orphans, err := run.dropOrphans()
	if err != nil {
		return result, err
	}
	if len(merged)+len(retired)+len(orphans) > 0 {
		if err := sc.Save(); err != nil {
			return nil, fmt.Errorf("failed to save graph: %w", err)
		}
	}

	held := heldBack(run.g, blocked)
	// Told whatever becomes of the restack, which may fail for the same reason.
	for _, b := range blocked {
		result.FailedPushes = append(result.FailedPushes, FailedPush{Branch: b.Branch, Reason: b.Reason})
	}
	if err := run.restack(run.toRestack(active, held)); err != nil {
		return result, err
	}

	if !opts.DownOnly {
		// Only what was compared with origin above: a lineage that widened since,
		// to the trunk's, would bring in branches that may be outdated.
		left := slices.Concat(merged, retired)
		toPush := slices.DeleteFunc(slices.Clone(active), func(b string) bool { return slices.Contains(left, b) })
		if err := pushAll(sc, result, toPush, held, blocked, run.progress); err != nil {
			return result, err
		}
		run.pushSharedGraph()
	}

	run.returnToOriginal()
	return result, nil
}

// syncRun is one run of Run: what its steps share.
type syncRun struct {
	sc     *stcontext.StaccatoContext
	g      *graph.Graph
	git    *git.Runner
	opts   Options
	result *Result
	// original is the branch to return to: the one checked out when the sync
	// began, or the trunk when that one was merged.
	original string
	// lineageOf is the branch whose lineage the sync is for: original, unless
	// that was renamed in another clone and left the stack here.
	lineageOf string
}

func (run *syncRun) progress(p Progress) {
	if run.opts.Progress != nil {
		run.opts.Progress(p)
	}
}

// reconcile finishes branch deletions an earlier sync deferred, then takes the
// stacks other clones published.
func (run *syncRun) reconcile() (*stackmeta.Report, error) {
	if !run.opts.DryRun {
		deferred, completed, err := retryPendingCleanup(run.sc)
		if err != nil {
			return nil, err
		}
		run.result.DeferredBranchDeletions = appendUnique(run.result.DeferredBranchDeletions, deferred...)
		run.result.CompletedBranchDeletions = appendUnique(run.result.CompletedBranchDeletions, completed...)
	}

	// After the local cleanup, so that deleted branches are not revived from
	// stale shared metadata.
	if run.sc.IsShared() {
		reconcileSharedGraph(run.g, run.sc.SharedRef(), run.git)
	}

	// This follows the shared graph, which leaves out branches this clone does
	// not have.
	report, err := run.sc.Reconcile()
	if err != nil {
		return nil, fmt.Errorf("failed to read the stack metadata: %w", err)
	}
	run.result.Notices = report.Notices
	return report, nil
}

// activeLineage is the lineage of the branch the sync began on, the only one
// it restacks and pushes. Its branches that exist only on origin are created
// first, except in a dry run.
func (run *syncRun) activeLineage() ([]string, error) {
	trunk := run.g.Root
	_, tracked := run.g.GetBranch(run.lineageOf)
	if run.original != trunk && tracked && !run.opts.DryRun {
		if _, err := run.sc.EnsureLocal(restack.GetLineage(run.g, run.lineageOf)); err != nil {
			return nil, err
		}
	}
	active := localLineage(run.sc, run.lineageOf)
	if run.original != trunk || run.opts.DryRun {
		return active, nil
	}
	// A branch checked out here needs the ones it is stacked on, which may
	// never have been.
	for _, branch := range active {
		if _, err := run.sc.EnsureLocal(restack.GetAncestors(run.g, branch)); err != nil {
			return nil, err
		}
	}
	return localLineage(run.sc, run.original), nil
}

// dryRun reports what a sync would do, changing nothing.
func (run *syncRun) dryRun(active []string) (*Result, error) {
	trunk := run.g.Root
	if run.git.RemoteBranchExists(trunk) {
		if behind, err := run.git.IsAncestor(trunk, "origin/"+trunk); err == nil && behind {
			current, _ := run.git.IsAncestor("origin/"+trunk, trunk)
			run.result.TrunkUpdated = !current
		}
	}
	merged, err := run.detectMerged()
	if err != nil {
		return nil, err
	}
	run.result.MergedBranches = merged
	if !run.opts.DownOnly {
		for _, branch := range active {
			if branch != trunk {
				run.result.PushedBranches = append(run.result.PushedBranches, branch)
			}
		}
	}
	return run.result, nil
}

// fastForwardTrunk brings the trunk up to origin's, where that is a fast
// forward.
func (run *syncRun) fastForwardTrunk() {
	trunk := run.g.Root
	if !run.git.RemoteBranchExists(trunk) {
		return
	}
	before, _ := run.git.GetCommitSHA(trunk)
	var err error
	if run.original == trunk {
		err = run.git.MergeFFOnly("origin/" + trunk)
	} else {
		err = run.git.FastForwardBranch(trunk, "origin/"+trunk)
	}
	if err == nil {
		after, _ := run.git.GetCommitSHA(trunk)
		run.result.TrunkUpdated = after != before
	}
}

func (run *syncRun) detectMerged() ([]string, error) {
	run.progress(Progress{Step: StepDetectMerged, Total: countLocal(run.sc)})
	merged, err := DetectMergedBranches(run.g, run.git, run.g.Root)
	if err != nil {
		return nil, fmt.Errorf("failed to detect merged branches: %w", err)
	}
	run.result.MergedBranches = merged
	return merged, nil
}

// removeMerged takes the merged branches out of their stacks and deletes
// them. One checked out here is left for the trunk first, with its changes
// stashed; one checked out in another worktree is deleted by a later sync.
func (run *syncRun) removeMerged(merged []string) error {
	for _, branch := range merged {
		if _, exists := run.g.GetBranch(branch); !exists {
			continue
		}
		unstack(run.g, branch)
		if err := run.leaveIfCheckedOut(branch); err != nil {
			return err
		}
		if err := run.deleteMerged(branch); err != nil {
			return err
		}
	}
	return nil
}

// leaveIfCheckedOut checks out the trunk if branch is checked out, stashing
// its uncommitted changes.
func (run *syncRun) leaveIfCheckedOut(branch string) error {
	if cur, _ := run.git.GetCurrentBranch(); cur != branch {
		return nil
	}
	if hasChanges, _ := run.git.HasUncommittedChanges(); hasChanges {
		run.git.StashPush(fmt.Sprintf("st-sync: changes from merged branch %s", branch))
		run.result.StashedFromBranch = branch
	}
	if err := run.git.CheckoutBranch(run.g.Root); err != nil {
		return fmt.Errorf("failed to checkout trunk '%s': %w", run.g.Root, err)
	}
	run.original = run.g.Root
	return nil
}

// deleteMerged deletes a merged branch, or records it for a later sync when
// another worktree has it checked out.
func (run *syncRun) deleteMerged(branch string) error {
	worktree, checkedOut, err := run.git.BranchWorktree(branch)
	if err != nil {
		return fmt.Errorf("failed to inspect worktrees before deleting merged branch '%s': %w", branch, err)
	}
	if checkedOut {
		run.result.DeferredBranchDeletions = appendUnique(run.result.DeferredBranchDeletions, branch)
		if err := addPendingCleanup(run.sc.GitDir(), branch); err != nil {
			return fmt.Errorf("failed to record deferred branch deletion for '%s' checked out at '%s': %w", branch, worktree, err)
		}
		return nil
	}
	if err := run.git.DeleteBranch(branch, true); err != nil {
		return fmt.Errorf("failed to delete merged branch '%s': %w", branch, err)
	}
	return nil
}

// dropGoneOnOrigin handles the branches whose metadata another clone removed,
// while the merge is not to be seen in the trunk: the branch was amended
// before it, or not merged but detached. Without the branch on origin, and with
// nothing here that was not published, there is nothing left to stack, and it
// is retired; otherwise taking it out of the stack here is the user's
// decision. It returns the retired branches.
func (run *syncRun) dropGoneOnOrigin(goneOnOrigin []string) ([]string, error) {
	var gone []string
	for _, branch := range goneOnOrigin {
		if _, tracked := run.g.GetBranch(branch); tracked {
			gone = append(gone, branch)
		}
	}
	retired, err := run.sc.Meta().Retired(gone)
	if err != nil {
		return nil, fmt.Errorf("failed to look for branches deleted on origin: %w", err)
	}
	run.result.Retired = retired
	for _, branch := range retired {
		unstack(run.g, branch)
	}
	for _, branch := range gone {
		if _, tracked := run.g.GetBranch(branch); tracked {
			run.result.TakenOut = append(run.result.TakenOut, branch)
		}
	}
	return retired, nil
}

// dropOrphans takes out of the graph the branches merged and deleted on the
// remote that this clone does not have either.
func (run *syncRun) dropOrphans() ([]string, error) {
	orphans, err := run.sc.Meta().Orphans(slices.Sorted(maps.Keys(run.g.Branches)))
	if err != nil {
		return nil, fmt.Errorf("failed to look for branches deleted on origin: %w", err)
	}
	for _, branch := range orphans {
		unstack(run.g, branch)
	}
	return orphans, nil
}

// toRestack is the part of the lineage active when the sync began that can be
// restacked: still in the graph, not held back, and with every branch below it
// here. Taking the lineage from before the cleanup matters when the active
// branch was merged: the trunk's lineage would be every stack in the graph.
func (run *syncRun) toRestack(active []string, held map[string]bool) []string {
	lineage := make([]string, 0, len(active))
	for _, branch := range active {
		if branch == run.g.Root {
			lineage = append(lineage, branch)
			continue
		}
		if _, exists := run.g.GetBranch(branch); !exists || held[branch] {
			continue
		}
		if missing := missingAncestor(run.sc, branch); missing != "" {
			run.result.Notices = append(run.result.Notices, fmt.Sprintf("%s was not restacked: %s, below it, is not in this clone", branch, missing))
			continue
		}
		lineage = append(lineage, branch)
	}
	return lineage
}

// restack rebases lineage onto its parents and saves the graph. A conflict
// stops the sync there, for 'st continue'.
func (run *syncRun) restack(lineage []string) error {
	if len(lineage) <= 1 { // just the trunk
		return nil
	}
	engine := restack.NewEngine(run.git, backup.NewManager(run.git, run.sc.RepoPath))
	engine.Progress = func(branch string, index, total int) {
		run.progress(Progress{Step: StepRestack, Branch: branch, Index: index, Total: total})
	}
	restacked, err := engine.RestackLineage(run.g, lineage)
	if err == nil {
		run.result.RestackedCount = len(restacked.Completed)
		run.sc.Save()
		return nil
	}
	if restacked != nil && restacked.Conflicts {
		run.result.Conflicts = true
		run.result.ConflictsAt = restacked.ConflictsAt
		stopped := restack.StopAtConflict(run.git, restacked.ConflictsAt, lineage)
		run.sc.Save()
		return stopped
	}
	// Nothing to resolve here, so nothing to stay for.
	run.git.CheckoutBranch(run.original)
	return fmt.Errorf("restack failed: %w", err)
}

// pushSharedGraph pushes the shared graph ref, in shared mode.
func (run *syncRun) pushSharedGraph() {
	if !run.sc.IsShared() {
		return
	}
	run.progress(Progress{Step: StepPushGraph})
	if err := run.git.PushRef(run.sc.SharedRef()); err != nil {
		run.result.FailedPushes = append(run.result.FailedPushes, pushFailure(run.sc.SharedRef(), err))
	}
}

// returnToOriginal checks out the branch the sync began on, if it still
// exists.
func (run *syncRun) returnToOriginal() {
	if run.original == "" {
		return
	}
	if exists, _ := run.git.BranchExists(run.original); exists {
		run.git.CheckoutBranch(run.original)
	}
}

// unstack takes branch out of the graph, moving its children onto its parent.
func unstack(g *graph.Graph, branch string) {
	b, ok := g.GetBranch(branch)
	if !ok {
		return
	}
	g.ReparentChildren(branch, b.Parent)
	g.RemoveBranch(branch)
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
