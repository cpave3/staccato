package context

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/graph"
	"github.com/cpave3/staccato/pkg/stackmeta"
)

// TrunkBranches are common trunk/root branch names that should be auto-detected as roots.
var TrunkBranches = []string{"main", "master", "develop", "trunk"}

// StaccatoContext holds the state a command works with: the stack graph, the git runner and the repository.
type StaccatoContext struct {
	Graph    *graph.Graph
	Git      *git.Runner
	RepoPath string
	// gitDir is the common git directory shared across worktrees (resolved via
	// --git-common-dir). Local graph storage lives under gitDir/stack/ so the
	// stack graph is visible from every worktree.
	gitDir string
	// sharedRef is the per-user ref path when in shared mode, or "" for local mode.
	sharedRef string
	// Notices are what Load has to tell the user.
	Notices []string
}

// Meta returns the store of the per-branch metadata refs.
func (sc *StaccatoContext) Meta() *stackmeta.Store {
	graphFile := sc.localPath()
	if sc.IsShared() {
		graphFile = ""
	}
	return stackmeta.NewStore(sc.Git, sc.gitDir, graphFile)
}

// GitDir returns the common git directory used for local graph storage.
// This is shared across worktrees.
func (sc *StaccatoContext) GitDir() string {
	return sc.gitDir
}

// IsTrunkBranch returns true if the branch name is a common trunk/root branch.
func IsTrunkBranch(name string) bool {
	for _, t := range TrunkBranches {
		if name == t {
			return true
		}
	}
	return false
}

// NewContext creates a StaccatoContext with the correct shared ref resolved.
// Use this when you have a graph in memory that needs to be saved.
func NewContext(g *graph.Graph, gitRunner *git.Runner, repoPath string) *StaccatoContext {
	gitDir, _ := gitRunner.GitCommonDir()
	if gitDir == "" {
		gitDir = filepath.Join(repoPath, ".git")
	}
	return &StaccatoContext{
		Graph:     g,
		Git:       gitRunner,
		RepoPath:  repoPath,
		gitDir:    gitDir,
		sharedRef: resolveSharedRef(gitRunner),
	}
}

// IsShared returns true if the context is using a shared graph ref.
func (sc *StaccatoContext) IsShared() bool {
	return sc.sharedRef != ""
}

// SharedRef returns the per-user shared graph ref path, or "" if local mode.
func (sc *StaccatoContext) SharedRef() string {
	return sc.sharedRef
}

// resolveSharedRef determines the per-user shared ref for this repo.
// Returns the ref path, or "" if no shared ref is active.
// Also handles migration from the legacy single ref.
func resolveSharedRef(gitRunner *git.Runner) string {
	email, err := gitRunner.GetUserEmail()
	if err != nil {
		// No email configured — check legacy ref only
		if gitRunner.RefExists(graph.SharedGraphRefLegacy) {
			return graph.SharedGraphRefLegacy
		}
		return ""
	}

	userRef := graph.UserGraphRef(email)

	// Per-user ref takes priority
	if gitRunner.RefExists(userRef) {
		return userRef
	}

	// Fall back to legacy ref (will be migrated on save)
	if gitRunner.RefExists(graph.SharedGraphRefLegacy) {
		return userRef // return the per-user ref — migration happens on save
	}

	return ""
}

// Load discovers the git root (starting from repoPath, or cwd if empty),
// loads the stack graph from either the shared ref or local file, and, if the
// clone publishes its stacks, brings it together with those fetched from origin
// (see pkg/stackmeta).
func Load(repoPath string) (*StaccatoContext, error) {
	gitRunner := git.NewRunner(repoPath)
	root, err := gitRunner.Run("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("not a git repository")
	}

	gitRunner = git.NewRunner(root)

	gitDir, err := gitRunner.GitCommonDir()
	if err != nil || gitDir == "" {
		return nil, fmt.Errorf("failed to resolve git directory: %w", err)
	}

	sc := &StaccatoContext{
		Git:       gitRunner,
		RepoPath:  root,
		gitDir:    gitDir,
		sharedRef: resolveSharedRef(gitRunner),
	}

	stored, err := sc.stored()
	if err != nil {
		return nil, err
	}
	if sc.Graph = stored; stored == nil {
		currentBranch, err := gitRunner.GetCurrentBranch()
		if err != nil {
			return nil, fmt.Errorf("failed to get current branch: %w", err)
		}
		sc.Graph = graph.NewGraph(currentBranch)
	}

	// The graph is usable without the metadata, so trouble with it is told
	// rather than returned.
	if err := sc.loadMeta(stored == nil); err != nil {
		sc.notice("stack metadata could not be read: %v", err)
	}
	return sc, nil
}

func (sc *StaccatoContext) notice(format string, args ...any) {
	sc.Notices = append(sc.Notices, fmt.Sprintf(format, args...))
}

// loadMeta sets this clone up to fetch metadata, the first time, and
// reconciles the graph with it.
func (sc *StaccatoContext) loadMeta(newGraph bool) error {
	added, err := sc.Meta().Setup()
	if err != nil {
		return err
	}
	if added {
		sc.notice("st now fetches stack metadata (%s*) from origin, so that stacks built in other clones appear here", stackmeta.RefPrefix)
		if err := sc.Meta().FetchOnce(); err != nil {
			sc.notice("the stacks on origin could not be fetched now; run 'git fetch' to get them")
		}
	}
	if newGraph {
		trunk, err := sc.Meta().Trunk(sc.Graph.Root)
		if err != nil {
			return err
		}
		sc.Graph.Root = trunk
	}
	report, err := sc.Reconcile()
	if err != nil {
		return err
	}
	for _, n := range report.Notices {
		sc.notice("%s", n)
	}
	return nil
}

// Reconcile brings the graph together with the metadata refs and stores it if
// that changed it.
func (sc *StaccatoContext) Reconcile() (*stackmeta.Report, error) {
	report, err := sc.Meta().Reconcile(sc.Graph)
	if err != nil {
		return nil, err
	}
	if report.Changed {
		if err := sc.write(); err != nil {
			return nil, err
		}
	}
	return report, nil
}

// TakePublished moves the named branches, given parents first, to what another
// clone published (see stackmeta.TakePublished), and fits the graph to them.
func (sc *StaccatoContext) TakePublished(names []string) (updated []string, blocked []stackmeta.Blocked, err error) {
	updated, blocked, err = sc.Meta().TakePublished(names)
	if err != nil || len(updated) == 0 {
		return updated, blocked, err
	}
	if _, err := sc.Reconcile(); err != nil {
		return updated, blocked, err
	}
	changed, err := sc.Meta().FitBases(sc.Graph, updated)
	if err == nil && changed {
		err = sc.Save()
	}
	return updated, blocked, err
}

// ReplaceRenamed takes a branch that another clone renamed out of the graph in
// favour of the one it was renamed to, which the metadata put there. If the git
// branch was renamed here too, the new one's base is made to fit its commits,
// which may not be the published ones.
func (sc *StaccatoContext) ReplaceRenamed(from, to string) error {
	g := sc.Graph
	was, ok := g.GetBranch(from)
	now, there := g.GetBranch(to)
	if !ok || !there {
		return fmt.Errorf("'%s' cannot take the place of '%s', as both have to be in the stack", to, from)
	}
	if !sc.Git.LocalBranchExists(from) {
		if tip, err := sc.Git.GetCommitSHA("refs/heads/" + to); err == nil {
			now.HeadSHA = tip
		}
		changedThere, err := sc.Meta().MoveAgreed(from, to)
		if err != nil {
			return err
		}
		now.BaseSHA = was.BaseSHA
		if changedThere {
			// The metadata's base goes with the published commits. One that
			// fits the commits here is no edit for other clones.
			if err := sc.write(); err != nil {
				return err
			}
		}
	}
	g.ReparentChildren(from, to)
	g.RemoveBranch(from)
	return sc.Save()
}

func (sc *StaccatoContext) localPath() string {
	return filepath.Join(sc.gitDir, "stack", "graph.json")
}

// stored returns the graph as last saved, or nil when there is none.
func (sc *StaccatoContext) stored() (*graph.Graph, error) {
	if sc.sharedRef == "" {
		g, err := graph.LoadGraph(sc.localPath())
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		// A clone that publishes rebuilds an unreadable file (empty or half
		// written) from its metadata refs. Elsewhere the file is the only copy
		// of the stacks, and a new graph saved over it would lose them.
		if err != nil && stackmeta.Enabled(sc.Git) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("local graph %s cannot be read: %w", sc.localPath(), err)
		}
		return g, nil
	}
	// Try per-user ref first, then legacy
	readRef := sc.sharedRef
	if !sc.Git.RefExists(readRef) {
		readRef = graph.SharedGraphRefLegacy
	}
	data, err := sc.Git.ReadBlobRef(readRef)
	if err != nil {
		return nil, fmt.Errorf("failed to read shared graph ref: %w", err)
	}
	g := &graph.Graph{}
	if err := json.Unmarshal(data, g); err != nil {
		return nil, fmt.Errorf("failed to unmarshal shared graph: %w", err)
	}
	if g.Branches == nil {
		g.Branches = make(map[string]*graph.Branch)
	}
	return g, nil
}

// Save persists the graph to either the shared ref or local file, and the
// metadata of every branch whose place in its stack changed to its ref, if the
// clone publishes its stacks.
func (sc *StaccatoContext) Save() error {
	before, err := sc.stored()
	if err != nil {
		// The shared ref may be gone (a fetch can prune it); it is rewritten.
		before = nil
	}
	restore, err := sc.Meta().Snapshot()
	if err != nil {
		return err
	}
	notices, err := sc.Meta().Save(before, sc.Graph)
	if err != nil {
		return err
	}
	sc.Notices = append(sc.Notices, notices...)
	if err := sc.write(); err != nil {
		// Metadata of a graph that was not stored would be taken for another
		// clone's by the next command.
		return errors.Join(err, restore())
	}
	return nil
}

// write persists the graph alone.
func (sc *StaccatoContext) write() error {
	if sc.sharedRef != "" {
		// Increment version on each shared save for reconciliation ordering.
		sc.Graph.Version++
		data, err := json.MarshalIndent(sc.Graph, "", "  ")
		if err != nil {
			return fmt.Errorf("failed to marshal graph: %w", err)
		}
		if err := sc.Git.WriteBlobRef(sc.sharedRef, data); err != nil {
			return fmt.Errorf("failed to write shared ref: %w", err)
		}
		// Migrate: clean up legacy ref if it still exists
		if sc.sharedRef != graph.SharedGraphRefLegacy && sc.Git.RefExists(graph.SharedGraphRefLegacy) {
			sc.Git.DeleteRef(graph.SharedGraphRefLegacy)
		}
		return nil
	}
	return sc.Graph.Save(sc.localPath())
}

// EnsureLocal creates the named branches that this clone knows only from
// origin, each tracking its remote branch, and returns the ones it created. In
// a clone that does not take other clones' stacks it creates none.
func (sc *StaccatoContext) EnsureLocal(names []string) ([]string, error) {
	return EnsureLocal(sc.Graph, sc.Git, names)
}

// EnsureLocal is StaccatoContext.EnsureLocal for callers without a context.
func EnsureLocal(g *graph.Graph, r *git.Runner, names []string) ([]string, error) {
	if !stackmeta.Enabled(r) {
		return nil, nil
	}
	var created []string
	for _, name := range names {
		if r.LocalBranchExists(name) || !r.RemoteBranchExists(name) || leftover(g, r, name) {
			continue
		}
		if _, err := r.Run("branch", "--track", name, "refs/remotes/origin/"+name); err != nil {
			return created, fmt.Errorf("failed to create '%s' from origin: %w", name, err)
		}
		created = append(created, name)
	}
	return created, nil
}

// leftover reports that all there is of a branch is a tracking ref from before
// it was merged: origin has no metadata for it, and the trunk has its changes.
func leftover(g *graph.Graph, r *git.Runner, name string) bool {
	if r.RefExists(stackmeta.TrackingPrefix + name) {
		return false
	}
	ref := "refs/remotes/origin/" + name
	tip, err := r.GetCommitSHA(ref)
	if b, ok := g.GetBranch(name); err != nil || ok && b.BaseSHA == tip {
		return false // it has no commits to have been merged
	}
	trunk := g.Root
	if r.RemoteBranchExists(trunk) {
		trunk = "refs/remotes/origin/" + trunk
	}
	if merged, err := r.IsAncestor(ref, trunk); err == nil && merged {
		return true
	}
	merged, err := r.MergeAddsNoChanges(trunk, ref)
	return err == nil && merged
}
