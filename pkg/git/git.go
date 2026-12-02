package git

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Runner provides an interface for running git commands
type Runner struct {
	repoPath string
}

// NewRunner creates a new git runner for the specified repository
func NewRunner(repoPath string) *Runner {
	return &Runner{repoPath: repoPath}
}

// RepoPath returns the repository path the runner was created with.
func (r *Runner) RepoPath() string {
	return r.repoPath
}

// Run executes a git command and returns the output
func (r *Runner) Run(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = r.repoPath
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s failed: %w\nOutput: %s", strings.Join(args, " "), err, string(output))
	}
	return strings.TrimSpace(string(output)), nil
}

// Output executes a git command with extra environment variables and optional
// stdin, returning stdout exactly as git wrote it. Unlike Run, stderr is only
// reported on failure, so the output is safe to parse. Use it for
// NUL-separated output, where trimming would corrupt a path that starts or
// ends with whitespace.
func (r *Runner) Output(env []string, stdin string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = r.repoPath
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s failed: %w\nOutput: %s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String(), nil
}

// RunWith is Output with surrounding whitespace trimmed, for commands that
// print a single value.
func (r *Runner) RunWith(env []string, stdin string, args ...string) (string, error) {
	out, err := r.Output(env, stdin, args...)
	return strings.TrimSpace(out), err
}

// GetCurrentBranch returns the name of the current branch
func (r *Runner) GetCurrentBranch() (string, error) {
	return r.Run("rev-parse", "--abbrev-ref", "HEAD")
}

// CreateBranch creates a new branch from the current HEAD
func (r *Runner) CreateBranch(name string) error {
	_, err := r.Run("branch", name)
	return err
}

// CreateAndCheckoutBranch creates a new branch and switches to it
func (r *Runner) CreateAndCheckoutBranch(name string) error {
	_, err := r.Run("checkout", "-b", name)
	return err
}

// CreateAndCheckoutBranchFrom creates a new branch from a specific start point and switches to it
func (r *Runner) CreateAndCheckoutBranchFrom(name, startPoint string) error {
	_, err := r.Run("checkout", "-b", name, startPoint)
	return err
}

// CheckoutBranch switches to an existing branch
func (r *Runner) CheckoutBranch(name string) error {
	if !r.LocalBranchExists(name) && r.RemoteBranchExists(name) {
		// Known only from origin. Named in full, because git guesses the
		// remote only when there is just one.
		_, err := r.Run("checkout", "--track", "-b", name, "refs/remotes/origin/"+name)
		return err
	}
	_, err := r.Run("checkout", name)
	return err
}

// GetCommitSHA returns the full SHA of a commit reference
func (r *Runner) GetCommitSHA(ref string) (string, error) {
	return r.Run("rev-parse", ref)
}

// EnableRerere enables git's rerere (reuse recorded resolution) feature
func (r *Runner) EnableRerere() error {
	_, err := r.Run("config", "rerere.enabled", "true")
	return err
}

// GetMergeBase returns the best common ancestor between two commits
func (r *Runner) GetMergeBase(a, b string) (string, error) {
	return r.Run("merge-base", a, b)
}

// Rebase rebases the current branch onto the specified target
func (r *Runner) Rebase(target string) error {
	_, err := r.Run("rebase", target)
	return err
}

// RebaseOnto rebases the current branch onto newBase, replaying only commits after upstream.
// Equivalent to: git rebase --onto <newBase> <upstream>
func (r *Runner) RebaseOnto(newBase, upstream string) error {
	_, err := r.Run("rebase", "--onto", newBase, upstream)
	return err
}

// RebaseContinue continues a rebase after conflict resolution
func (r *Runner) RebaseContinue() error {
	_, err := r.Run("-c", "core.editor=true", "rebase", "--continue")
	return err
}

// RebaseAbort aborts the current rebase operation
func (r *Runner) RebaseAbort() error {
	_, err := r.Run("rebase", "--abort")
	return err
}

// IsRebaseInProgress checks if a rebase is currently in progress
func (r *Runner) IsRebaseInProgress() (bool, error) {
	output, err := r.Run("rev-parse", "--git-path", "rebase-merge")
	if err != nil {
		return false, err
	}

	// Check if the rebase directory exists
	cmd := exec.Command("test", "-d", output)
	cmd.Dir = r.repoPath
	err = cmd.Run()
	if err == nil {
		return true, nil
	}

	// Also check for rebase-apply
	output, err = r.Run("rev-parse", "--git-path", "rebase-apply")
	if err != nil {
		return false, err
	}

	cmd = exec.Command("test", "-d", output)
	cmd.Dir = r.repoPath
	err = cmd.Run()
	return err == nil, nil
}

// BranchExists checks if a branch exists
func (r *Runner) BranchExists(name string) (bool, error) {
	_, err := r.Run("rev-parse", "--verify", name)
	return err == nil, nil
}

// LocalBranchExists checks if there is a local branch of that name. Unlike
// BranchExists, a tag or any other revision of that name does not count.
func (r *Runner) LocalBranchExists(name string) bool {
	_, err := r.Run("rev-parse", "--verify", "--quiet", "refs/heads/"+name)
	return err == nil
}

// PushError is a push that git refused or could not make.
type PushError struct {
	// Ref is the branch or ref that was pushed.
	Ref string
	// Reason is the line of git's output that says why (see PushReason).
	Reason string
	// Output is everything git wrote to standard error.
	Output string
	err    error
}

func (e *PushError) Error() string {
	return fmt.Sprintf("push of %s failed: %s", e.Ref, e.Reason)
}

func (e *PushError) Unwrap() error { return e.err }

// PushReason picks the line of a failed push's standard error that says why
// it failed: the status line git printed for the refused ref ("! [remote
// rejected] x -> x (…)"), else the last fatal:, error: or remote: line other
// than git's generic "failed to push some refs", else the last non-empty line.
func PushReason(stderr string) string {
	var lines []string
	for _, line := range strings.Split(stderr, "\n") {
		// Progress rewrites one line with carriage returns; keep its last form.
		if i := strings.LastIndex(line, "\r"); i >= 0 {
			line = line[i+1:]
		}
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "!") {
			return lines[i]
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		if strings.HasPrefix(line, "error: failed to push some refs") {
			continue
		}
		if strings.HasPrefix(line, "fatal:") || strings.HasPrefix(line, "error:") || strings.HasPrefix(line, "remote:") {
			return line
		}
	}
	if len(lines) > 0 {
		return lines[len(lines)-1]
	}
	return ""
}

// push runs git push with args and returns a *PushError naming ref when it fails.
func (r *Runner) push(ref string, args ...string) error {
	cmd := exec.Command("git", append([]string{"push"}, args...)...)
	cmd.Dir = r.repoPath
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		reason := PushReason(stderr.String())
		if reason == "" {
			reason = err.Error()
		}
		return &PushError{Ref: ref, Reason: reason, Output: stderr.String(), err: err}
	}
	return nil
}

// PushArgs runs git push with args. A failure is a *PushError naming ref, the
// branch or ref the push is for.
func (r *Runner) PushArgs(ref string, args ...string) error {
	return r.push(ref, args...)
}

// Push pushes a branch to origin with upstream tracking. A failure is a
// *PushError with git's reason.
func (r *Runner) Push(branch string, force bool) error {
	args := []string{"-u", "origin", branch}
	if force {
		args = append(args, "--force-with-lease")
	}
	return r.push(branch, args...)
}

// PushAll pushes all branches in the stack to the remote
func (r *Runner) PushAll(branches []string, dryRun bool) error {
	for _, branch := range branches {
		args := []string{"push", "-u", "origin", branch}
		if dryRun {
			args = append(args, "--dry-run")
		}
		_, err := r.Run(args...)
		if err != nil {
			return fmt.Errorf("failed to push branch %s: %w", branch, err)
		}
	}
	return nil
}

// Fetch fetches updates from the remote
func (r *Runner) Fetch() error {
	_, err := r.Run("fetch", "origin")
	return err
}

// FetchPrune fetches from origin and prunes deleted remote branches
func (r *Runner) FetchPrune() error {
	_, err := r.Run("fetch", "origin", "--prune")
	return err
}

// RemoteBranchExists checks if a branch exists on the remote
func (r *Runner) RemoteBranchExists(name string) bool {
	_, err := r.Run("rev-parse", "--verify", "refs/remotes/origin/"+name)
	return err == nil
}

// IsAncestor checks if ancestor is an ancestor of commit
func (r *Runner) IsAncestor(ancestor, commit string) (bool, error) {
	cmd := exec.Command("git", "merge-base", "--is-ancestor", ancestor, commit)
	cmd.Dir = r.repoPath
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	// Exit code 1 means not an ancestor (not an error)
	if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// DiffIsEmpty checks if there are no differences between two refs
func (r *Runner) DiffIsEmpty(a, b string) (bool, error) {
	output, err := r.Run("diff", a+".."+b)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(output) == "", nil
}

// MergeAddsNoChanges reports whether merging branch into target would produce
// no tree changes — i.e. all of branch's changes are already in target. Unlike
// DiffIsEmpty, this detects squash-merged branches even when target has picked
// up other changes since (e.g. another stacked branch squash-merged on top).
func (r *Runner) MergeAddsNoChanges(target, branch string) (bool, error) {
	cmd := exec.Command("git", "merge-tree", "--write-tree", target, branch)
	cmd.Dir = r.repoPath
	output, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			// Exit code 1 means the merge has conflicts: branch is not merged.
			return false, nil
		}
		// merge-tree --write-tree requires git >= 2.38; fall back to the
		// tree-identity check on older gits.
		return r.DiffIsEmpty(target, branch)
	}

	// First output line is the OID of the merged tree.
	mergedTree := strings.TrimSpace(strings.SplitN(string(output), "\n", 2)[0])
	targetTree, err := r.Run("rev-parse", target+"^{tree}")
	if err != nil {
		return false, err
	}
	return mergedTree == targetTree, nil
}

// Pick is the outcome of applying a commit with CherryPickTree.
type Pick struct {
	// Tree is the resulting tree. It is empty when the pick conflicted.
	Tree       string
	Conflicted bool
	// Paths are the conflicted paths.
	Paths []string
}

// CherryPickTree computes the tree that results from applying commit on top of
// onto, without touching the index or the working tree. It needs git 2.40 or
// newer.
func (r *Runner) CherryPickTree(onto, commit string) (Pick, error) {
	cmd := exec.Command("git", "merge-tree", "--write-tree", "-z", "--name-only", "--no-messages", "--merge-base="+commit+"^", onto, commit)
	cmd.Dir = r.repoPath
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	// NUL-separated: the OID of the merged tree, then any conflicted paths.
	var fields []string
	for _, field := range strings.Split(stdout.String(), "\x00") {
		if field != "" {
			fields = append(fields, field)
		}
	}
	if err != nil {
		// Exit code 1 means the pick conflicted. The exit status decides, not
		// the path list, which git may leave empty.
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			pick := Pick{Conflicted: true}
			if len(fields) > 1 {
				pick.Paths = fields[1:]
			}
			return pick, nil
		}
		return Pick{}, fmt.Errorf("git merge-tree failed (it needs git 2.40 or newer): %w\nOutput: %s", err, stderr.String())
	}
	if len(fields) == 0 {
		return Pick{}, fmt.Errorf("git merge-tree printed no tree")
	}
	return Pick{Tree: fields[0]}, nil
}

// FastForwardBranch updates a branch ref to point to target without checkout
func (r *Runner) FastForwardBranch(branch, target string) error {
	sha, err := r.GetCommitSHA(target)
	if err != nil {
		return fmt.Errorf("failed to resolve %s: %w", target, err)
	}
	_, err = r.Run("update-ref", "refs/heads/"+branch, sha)
	return err
}

// MergeFFOnly performs a fast-forward only merge
func (r *Runner) MergeFFOnly(target string) error {
	_, err := r.Run("merge", "--ff-only", target)
	return err
}

// HasRemote checks if the repository has a remote configured
func (r *Runner) HasRemote() (bool, error) {
	output, err := r.Run("remote")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(output) != "", nil
}

// GetBranchSHA returns the SHA of a branch
func (r *Runner) GetBranchSHA(name string) (string, error) {
	return r.Run("rev-parse", name)
}

// DeleteBranch deletes a branch
func (r *Runner) DeleteBranch(name string, force bool) error {
	flag := "-d"
	if force {
		flag = "-D"
	}
	_, err := r.Run("branch", flag, name)
	return err
}

// RenameBranch renames a local branch, in whichever worktree it is checked
// out. It fails when there is a branch of the new name.
func (r *Runner) RenameBranch(oldName, newName string) error {
	_, err := r.Run("branch", "-m", oldName, newName)
	return err
}

// Tracks reports whether a local branch's upstream is remote's branch of the
// given name.
func (r *Runner) Tracks(branch, remote, name string) bool {
	remoteName, _ := r.Run("config", "--get", "branch."+branch+".remote")
	merge, _ := r.Run("config", "--get", "branch."+branch+".merge")
	return remoteName == remote && merge == "refs/heads/"+name
}

// UnsetUpstream makes a local branch track nothing.
func (r *Runner) UnsetUpstream(branch string) error {
	_, err := r.Run("branch", "--unset-upstream", branch)
	return err
}

// Worktrees returns the path of every worktree of the repository.
func (r *Runner) Worktrees() ([]string, error) {
	output, err := r.Run("worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, line := range strings.Split(output, "\n") {
		if path, ok := strings.CutPrefix(line, "worktree "); ok {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

// BranchWorktree returns the path of the worktree where branch is checked out.
func (r *Runner) BranchWorktree(branch string) (string, bool, error) {
	output, err := r.Run("worktree", "list", "--porcelain")
	if err != nil {
		return "", false, err
	}

	var worktree string
	for _, line := range strings.Split(output, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			worktree = strings.TrimPrefix(line, "worktree ")
		case line == "branch refs/heads/"+branch:
			return worktree, true, nil
		}
	}
	return "", false, nil
}

// GetUserEmail returns the configured git user.email.
func (r *Runner) GetUserEmail() (string, error) {
	return r.Run("config", "user.email")
}

// GitDir returns the absolute path to the repository's git directory.
// In a normal repo this is <repo>/.git; in a worktree it is the per-worktree
// gitdir (e.g. <main>/.git/worktrees/<name>). The returned path is always a
// real directory, so files like stack/graph.json can be created under it
// regardless of whether the working tree's .git entry is a file or a directory.
func (r *Runner) GitDir() (string, error) {
	return r.Run("rev-parse", "--absolute-git-dir")
}

// GitCommonDir returns the absolute path to the common git directory shared
// across all worktrees (the main repo's .git). Useful for refs and config
// that should be shared rather than per-worktree. The returned path is
// absolute (git rev-parse --git-common-dir can be relative in older gits).
func (r *Runner) GitCommonDir() (string, error) {
	dir, err := r.Run("rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(r.repoPath, dir)
	}
	return dir, nil
}

// GetRemoteURL returns the URL of the named remote
func (r *Runner) GetRemoteURL(name string) (string, error) {
	return r.Run("remote", "get-url", name)
}

// CopyBranch creates a backup of a branch with a new name
func (r *Runner) CopyBranch(source, destination string) error {
	_, err := r.Run("branch", destination, source)
	return err
}

// RefExists checks if an arbitrary ref exists
func (r *Runner) RefExists(ref string) bool {
	_, err := r.Run("rev-parse", "--verify", ref)
	return err == nil
}

// ReadBlobRef reads the raw content stored at a ref (e.g. a blob ref)
func (r *Runner) ReadBlobRef(ref string) ([]byte, error) {
	output, err := r.Run("show", ref)
	if err != nil {
		return nil, err
	}
	return []byte(output), nil
}

// WriteBlobRef writes data as a blob and points ref at it
func (r *Runner) WriteBlobRef(ref string, data []byte) error {
	cmd := exec.Command("git", "hash-object", "-w", "--stdin")
	cmd.Dir = r.repoPath
	cmd.Stdin = strings.NewReader(string(data))
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git hash-object failed: %w\nOutput: %s", err, out)
	}
	sha := strings.TrimSpace(string(out))
	_, err = r.Run("update-ref", ref, sha)
	return err
}

// DeleteRef removes a ref
func (r *Runner) DeleteRef(ref string) error {
	_, err := r.Run("update-ref", "-d", ref)
	return err
}

// PushRef pushes a single ref to origin (force, since it's mutable state). A
// failure is a *PushError with git's reason.
func (r *Runner) PushRef(ref string) error {
	return r.push(ref, "origin", ref+":"+ref, "--force")
}

// FetchRef fetches a single ref from origin. Returns error on failure.
func (r *Runner) FetchRef(ref string) error {
	_, err := r.Run("fetch", "origin", ref+":"+ref)
	return err
}

// AddFetchRefspec adds a fetch refspec to remote.origin.fetch
func (r *Runner) AddFetchRefspec(refspec string) error {
	_, err := r.Run("config", "--add", "remote.origin.fetch", refspec)
	return err
}

// RemoveFetchRefspec removes a fetch refspec from remote.origin.fetch
func (r *Runner) RemoveFetchRefspec(refspec string) error {
	_, err := r.Run("config", "--fixed-value", "--unset", "remote.origin.fetch", refspec)
	return err
}

// HasFetchRefspec checks if a fetch refspec pattern is configured
func (r *Runner) HasFetchRefspec(pattern string) bool {
	output, err := r.Run("config", "--get-all", "remote.origin.fetch")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, pattern) {
			return true
		}
	}
	return false
}

// HasUncommittedChanges checks if the working tree has any uncommitted changes
func (r *Runner) HasUncommittedChanges() (bool, error) {
	output, err := r.Run("status", "--porcelain")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(output) != "", nil
}

// TrackedChanges returns git's short status of the changes to tracked files
// in the working tree and index, or "" when there are none.
func (r *Runner) TrackedChanges() (string, error) {
	out, err := r.Output(nil, "", "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return "", fmt.Errorf("check working tree: %w", err)
	}
	return strings.TrimRight(out, "\n"), nil
}

// StashPush stashes uncommitted changes with a descriptive message
func (r *Runner) StashPush(message string) error {
	_, err := r.Run("stash", "push", "-m", message)
	return err
}

// Diff returns diff output, optionally staged and/or filtered to paths
func (r *Runner) Diff(staged bool, paths []string) (string, error) {
	args := []string{"diff"}
	if staged {
		args = append(args, "--staged")
	}
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, paths...)
	}
	return r.Run(args...)
}

// StashPop pops the top stash entry
func (r *Runner) StashPop() error {
	_, err := r.Run("stash", "pop")
	return err
}

// GetAllBranches returns all local branch names
func (r *Runner) GetAllBranches() ([]string, error) {
	output, err := r.Run("branch", "--format=%(refname:short)")
	if err != nil {
		return nil, err
	}

	var branches []string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			branches = append(branches, line)
		}
	}
	return branches, nil
}
