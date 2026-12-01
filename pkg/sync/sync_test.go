package sync

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	stcontext "github.com/cpave3/staccato/pkg/context"
	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/graph"
)

func initRepoWithCommit(t *testing.T) (string, *git.Runner) {
	t.Helper()
	tmpDir := t.TempDir()
	cmd := exec.Command("git", "init", "-b", "main")
	cmd.Dir = tmpDir
	if err := cmd.Run(); err != nil {
		t.Fatalf("failed to init git repo: %v", err)
	}
	exec.Command("git", "-C", tmpDir, "config", "user.email", "test@test.com").Run()
	exec.Command("git", "-C", tmpDir, "config", "user.name", "Test User").Run()
	testFile := filepath.Join(tmpDir, "test.txt")
	os.WriteFile(testFile, []byte("test"), 0644)
	exec.Command("git", "-C", tmpDir, "add", ".").Run()
	exec.Command("git", "-C", tmpDir, "commit", "-m", "initial").Run()
	return tmpDir, git.NewRunner(tmpDir)
}

func TestReconcileGraphs(t *testing.T) {
	t.Run("remote_only_branch_local_git_exists", func(t *testing.T) {
		tmpDir, gitRunner := initRepoWithCommit(t)

		// Create a branch in git
		exec.Command("git", "-C", tmpDir, "branch", "remote-feat").Run()

		local := graph.NewGraph("main")
		remote := graph.NewGraph("main")
		sha, _ := gitRunner.GetBranchSHA("remote-feat")
		remote.AddBranch("remote-feat", "main", "abc", sha)

		result := ReconcileGraphs(local, remote, gitRunner)
		if _, ok := result.Branches["remote-feat"]; !ok {
			t.Error("remote-only branch with local git should be included")
		}
	})

	t.Run("earlier_names_are_kept", func(t *testing.T) {
		tmpDir, gitRunner := initRepoWithCommit(t)
		exec.Command("git", "-C", tmpDir, "branch", "bb").Run()
		local, remote := graph.NewGraph("main"), graph.NewGraph("main")
		local.AddBranch("bb", "main", "abc", "def")
		local.RecordRename("b", "bb")

		result := ReconcileGraphs(local, remote, gitRunner)
		if got := result.RenamedFrom("bb"); len(got) != 1 || got[0] != "b" {
			t.Errorf("RenamedFrom(bb) = %v, want [b]", got)
		}
	})

	t.Run("remote_only_branch_local_git_missing", func(t *testing.T) {
		_, gitRunner := initRepoWithCommit(t)

		local := graph.NewGraph("main")
		remote := graph.NewGraph("main")
		remote.AddBranch("no-local", "main", "abc", "def")

		result := ReconcileGraphs(local, remote, gitRunner)
		if _, ok := result.Branches["no-local"]; ok {
			t.Error("remote-only branch without local git should be excluded")
		}
	})

	t.Run("local_only_branch_git_exists", func(t *testing.T) {
		tmpDir, gitRunner := initRepoWithCommit(t)

		exec.Command("git", "-C", tmpDir, "branch", "local-feat").Run()

		local := graph.NewGraph("main")
		sha, _ := gitRunner.GetBranchSHA("local-feat")
		local.AddBranch("local-feat", "main", "abc", sha)
		remote := graph.NewGraph("main")

		result := ReconcileGraphs(local, remote, gitRunner)
		if _, ok := result.Branches["local-feat"]; !ok {
			t.Error("local-only branch with git should be included")
		}
	})

	t.Run("local_only_branch_git_missing", func(t *testing.T) {
		_, gitRunner := initRepoWithCommit(t)

		local := graph.NewGraph("main")
		local.AddBranch("ghost", "main", "abc", "def")
		remote := graph.NewGraph("main")

		result := ReconcileGraphs(local, remote, gitRunner)
		if _, ok := result.Branches["ghost"]; ok {
			t.Error("local-only branch without git should be excluded")
		}
	})

	t.Run("shared_branch_same_sha", func(t *testing.T) {
		tmpDir, gitRunner := initRepoWithCommit(t)

		exec.Command("git", "-C", tmpDir, "branch", "shared").Run()
		sha, _ := gitRunner.GetBranchSHA("shared")

		local := graph.NewGraph("main")
		local.AddBranch("shared", "main", "abc", sha)
		remote := graph.NewGraph("main")
		remote.AddBranch("shared", "main", "abc", sha)

		result := ReconcileGraphs(local, remote, gitRunner)
		b, ok := result.Branches["shared"]
		if !ok {
			t.Fatal("shared branch should be present")
		}
		if b.HeadSHA != sha {
			t.Errorf("expected HeadSHA %s, got %s", sha, b.HeadSHA)
		}
	})

	t.Run("shared_branch_local_ahead", func(t *testing.T) {
		tmpDir, gitRunner := initRepoWithCommit(t)

		// Create branch and add a commit
		exec.Command("git", "-C", tmpDir, "checkout", "-b", "shared").Run()
		baseSHA, _ := gitRunner.GetBranchSHA("main")
		os.WriteFile(filepath.Join(tmpDir, "extra.txt"), []byte("extra"), 0644)
		exec.Command("git", "-C", tmpDir, "add", ".").Run()
		exec.Command("git", "-C", tmpDir, "commit", "-m", "extra").Run()
		localSHA, _ := gitRunner.GetBranchSHA("shared")
		exec.Command("git", "-C", tmpDir, "checkout", "main").Run()

		local := graph.NewGraph("main")
		local.AddBranch("shared", "main", "abc", localSHA)
		remote := graph.NewGraph("main")
		remote.AddBranch("shared", "main", "abc", baseSHA)

		result := ReconcileGraphs(local, remote, gitRunner)
		b, ok := result.Branches["shared"]
		if !ok {
			t.Fatal("shared branch should be present")
		}
		if b.HeadSHA != localSHA {
			t.Errorf("expected local HeadSHA %s (local ahead), got %s", localSHA, b.HeadSHA)
		}
	})

	t.Run("higher_version_wins", func(t *testing.T) {
		tmpDir, gitRunner := initRepoWithCommit(t)

		exec.Command("git", "-C", tmpDir, "checkout", "-b", "shared").Run()
		os.WriteFile(filepath.Join(tmpDir, "extra.txt"), []byte("extra"), 0644)
		exec.Command("git", "-C", tmpDir, "add", ".").Run()
		exec.Command("git", "-C", tmpDir, "commit", "-m", "extra").Run()
		remoteSHA, _ := gitRunner.GetBranchSHA("shared")
		exec.Command("git", "-C", tmpDir, "checkout", "main").Run()

		baseSHA, _ := gitRunner.GetBranchSHA("main")

		// Local version 1, remote version 2 — remote wins as base
		local := graph.NewGraph("main")
		local.Version = 1
		local.AddBranch("shared", "main", "abc", baseSHA)
		remote := graph.NewGraph("main")
		remote.Version = 2
		remote.AddBranch("shared", "main", "abc", remoteSHA)

		result := ReconcileGraphs(local, remote, gitRunner)
		b, ok := result.Branches["shared"]
		if !ok {
			t.Fatal("shared branch should be present")
		}
		// Remote has higher version, so its metadata wins
		if b.HeadSHA != remoteSHA {
			t.Errorf("expected remote HeadSHA %s (higher version), got %s", remoteSHA, b.HeadSHA)
		}
	})

	t.Run("shared_branch_local_parent_preferred", func(t *testing.T) {
		tmpDir, gitRunner := initRepoWithCommit(t)

		// Create a branch in git
		exec.Command("git", "-C", tmpDir, "checkout", "-b", "feat").Run()
		os.WriteFile(filepath.Join(tmpDir, "feat.txt"), []byte("feat"), 0644)
		exec.Command("git", "-C", tmpDir, "add", ".").Run()
		exec.Command("git", "-C", tmpDir, "commit", "-m", "feat").Run()
		sha, _ := gitRunner.GetBranchSHA("feat")
		exec.Command("git", "-C", tmpDir, "checkout", "main").Run()

		// Local: feat reparented to main (after merge removal of old parent)
		local := graph.NewGraph("main")
		local.AddBranch("feat", "main", "local-base", sha)

		// Remote: stale graph still has feat with old parent
		remote := graph.NewGraph("main")
		remote.AddBranch("feat", "old-parent", "remote-base", sha)

		result := ReconcileGraphs(local, remote, gitRunner)
		b, ok := result.Branches["feat"]
		if !ok {
			t.Fatal("feat should be present")
		}
		// Local parent should win (reflects reparenting from merge removal)
		if b.Parent != "main" {
			t.Errorf("expected local parent %q, got %q", "main", b.Parent)
		}
		if b.BaseSHA != "local-base" {
			t.Errorf("expected local BaseSHA %q, got %q", "local-base", b.BaseSHA)
		}
	})
}

func initRepoWithRemote(t *testing.T) (string, string, *git.Runner) {
	t.Helper()
	// Create the "remote" bare repo
	bareDir := t.TempDir()
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run(bareDir, "init", "--bare", "-b", "main")

	// Clone it to get a working repo with origin set up
	tmpDir := t.TempDir()
	run(tmpDir, "clone", bareDir, "repo")
	repoDir := filepath.Join(tmpDir, "repo")
	run(repoDir, "config", "user.email", "test@test.com")
	run(repoDir, "config", "user.name", "Test User")

	// Initial commit
	os.WriteFile(filepath.Join(repoDir, "init.txt"), []byte("init"), 0644)
	run(repoDir, "add", ".")
	run(repoDir, "commit", "-m", "initial")
	run(repoDir, "push", "origin", "main")

	return repoDir, bareDir, git.NewRunner(repoDir)
}

func TestSyncRestacksOnlyCurrentLineage(t *testing.T) {
	repoDir, bareDir, gitRunner := initRepoWithRemote(t)
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	// Create lineage A: main -> feat-a1 -> feat-a2
	run(repoDir, "checkout", "-b", "feat-a1")
	os.WriteFile(filepath.Join(repoDir, "a1.txt"), []byte("a1"), 0644)
	run(repoDir, "add", ".")
	run(repoDir, "commit", "-m", "a1")
	a1SHA := getSHA(t, repoDir, "feat-a1")

	run(repoDir, "checkout", "-b", "feat-a2")
	os.WriteFile(filepath.Join(repoDir, "a2.txt"), []byte("a2"), 0644)
	run(repoDir, "add", ".")
	run(repoDir, "commit", "-m", "a2")

	// Create lineage B: main -> feat-b1
	run(repoDir, "checkout", "main")
	run(repoDir, "checkout", "-b", "feat-b1")
	os.WriteFile(filepath.Join(repoDir, "b1.txt"), []byte("b1"), 0644)
	run(repoDir, "add", ".")
	run(repoDir, "commit", "-m", "b1")
	b1SHABefore := getSHA(t, repoDir, "feat-b1")

	// Push all branches
	run(repoDir, "push", "origin", "feat-a1")
	run(repoDir, "push", "origin", "feat-a2")
	run(repoDir, "push", "origin", "feat-b1")

	// Build the graph
	mainSHA := getSHA(t, repoDir, "main")
	g := graph.NewGraph("main")
	g.AddBranch("feat-a1", "main", mainSHA, a1SHA)
	a2SHA := getSHA(t, repoDir, "feat-a2")
	g.AddBranch("feat-a2", "feat-a1", a1SHA, a2SHA)
	g.AddBranch("feat-b1", "main", mainSHA, b1SHABefore)

	// Advance trunk on origin (simulate someone merging a PR)
	// Clone fresh to make the commit on origin
	advanceDir := t.TempDir()
	run(advanceDir, "clone", bareDir, "adv")
	advDir := filepath.Join(advanceDir, "adv")
	run(advDir, "config", "user.email", "test@test.com")
	run(advDir, "config", "user.name", "Test User")
	os.WriteFile(filepath.Join(advDir, "trunk-advance.txt"), []byte("new"), 0644)
	run(advDir, "add", ".")
	run(advDir, "commit", "-m", "trunk advance")
	run(advDir, "push", "origin", "main")

	// Checkout lineage A branch and run sync
	run(repoDir, "checkout", "feat-a2")

	sc := stcontext.NewContext(g, gitRunner, repoDir)
	result, err := Run(sc, Options{})
	if err != nil {
		t.Fatalf("sync failed: %v", err)
	}

	// feat-b1 should NOT have been restacked (its SHA should be unchanged)
	b1SHAAfter := getSHA(t, repoDir, "feat-b1")
	if b1SHAAfter != b1SHABefore {
		t.Errorf("feat-b1 was restacked but shouldn't have been (outside current lineage)\nbefore: %s\nafter:  %s", b1SHABefore, b1SHAAfter)
	}

	// feat-a1 and feat-a2 SHOULD have been restacked (they're in the current lineage)
	if result.RestackedCount == 0 {
		t.Error("expected some branches to be restacked in the current lineage")
	}
}

func TestSyncFromMergedBranchRestacksOnlyItsSurvivingLineage(t *testing.T) {
	testSyncMergedParentWithUnrelatedWorktree(t, "merged-pr", "main")
}

func TestSyncFromSurvivingStackRestacksOnlyActiveLineage(t *testing.T) {
	testSyncMergedParentWithUnrelatedWorktree(t, "active-pr", "active-pr")
}

func testSyncMergedParentWithUnrelatedWorktree(t *testing.T, startingBranch, expectedBranch string) {
	t.Helper()
	repoDir, bareDir, gitRunner := initRepoWithRemote(t)
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	commitFile := func(branch, parent, filename string) string {
		t.Helper()
		run(repoDir, "checkout", parent)
		run(repoDir, "checkout", "-b", branch)
		os.WriteFile(filepath.Join(repoDir, filename), []byte(branch), 0644)
		run(repoDir, "add", filename)
		run(repoDir, "commit", "-m", branch)
		return getSHA(t, repoDir, branch)
	}

	mainSHA := getSHA(t, repoDir, "main")
	mergedSHA := commitFile("merged-pr", "main", "merged.txt")
	activeSHA := commitFile("active-pr", "merged-pr", "active.txt")
	unrelatedSHA := commitFile("unrelated-pr", "main", "unrelated.txt")

	g := graph.NewGraph("main")
	g.AddBranch("merged-pr", "main", mainSHA, mergedSHA)
	g.AddBranch("active-pr", "merged-pr", mergedSHA, activeSHA)
	g.AddBranch("unrelated-pr", "main", mainSHA, unrelatedSHA)

	worktreeDir := filepath.Join(t.TempDir(), "unrelated-worktree")
	run(repoDir, "checkout", startingBranch)
	run(repoDir, "worktree", "add", worktreeDir, "unrelated-pr")

	// Simulate GitHub merging merged-pr and deleting its remote branch.
	run(repoDir, "push", "origin", "merged-pr")
	run(bareDir, "update-ref", "refs/heads/main", mergedSHA)
	run(bareDir, "update-ref", "-d", "refs/heads/merged-pr")

	sc := stcontext.NewContext(g, gitRunner, repoDir)
	result, err := Run(sc, Options{DownOnly: true})
	if err != nil {
		t.Fatalf("sync failed: %v", err)
	}

	if _, exists := g.Branches["merged-pr"]; exists {
		t.Error("merged-pr should be removed from the graph")
	}
	active := g.Branches["active-pr"]
	if active == nil {
		t.Fatal("active-pr should remain in the graph")
	}
	if active.Parent != "main" {
		t.Errorf("active-pr parent = %q, want main", active.Parent)
	}
	mainAfter := getSHA(t, repoDir, "main")
	mergeBase := getMergeBase(t, repoDir, "active-pr", "main")
	if mergeBase != mainAfter {
		t.Errorf("active-pr was not restacked onto main: merge-base = %s, main = %s", mergeBase, mainAfter)
	}
	if got := getSHA(t, repoDir, "unrelated-pr"); got != unrelatedSHA {
		t.Errorf("unrelated-pr changed: got %s, want %s", got, unrelatedSHA)
	}
	if result.RestackedCount != 1 {
		t.Errorf("restacked count = %d, want 1", result.RestackedCount)
	}
	current, err := gitRunner.GetCurrentBranch()
	if err != nil {
		t.Fatalf("get current branch: %v", err)
	}
	if current != expectedBranch {
		t.Errorf("current branch = %q, want %q", current, expectedBranch)
	}
}

func TestSyncReportsFailureToCheckoutTrunkFromMergedBranch(t *testing.T) {
	repoDir, bareDir, gitRunner := initRepoWithRemote(t)
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	mainSHA := getSHA(t, repoDir, "main")
	run(repoDir, "checkout", "-b", "merged-pr")
	os.WriteFile(filepath.Join(repoDir, "merged.txt"), []byte("merged"), 0644)
	run(repoDir, "add", "merged.txt")
	run(repoDir, "commit", "-m", "merged-pr")
	mergedSHA := getSHA(t, repoDir, "merged-pr")

	g := graph.NewGraph("main")
	g.AddBranch("merged-pr", "main", mainSHA, mergedSHA)
	mainWorktree := filepath.Join(t.TempDir(), "main-worktree")
	run(repoDir, "worktree", "add", mainWorktree, "main")
	run(repoDir, "push", "origin", "merged-pr")
	run(bareDir, "update-ref", "refs/heads/main", mergedSHA)
	run(bareDir, "update-ref", "-d", "refs/heads/merged-pr")

	sc := stcontext.NewContext(g, gitRunner, repoDir)
	_, err := Run(sc, Options{DownOnly: true})
	if err == nil {
		t.Fatal("sync should fail when trunk cannot be checked out")
	}
}

func TestSyncDefersDeletingMergedBranchCheckedOutInWorktree(t *testing.T) {
	repoDir, bareDir, gitRunner := initRepoWithRemote(t)
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	mainSHA := getSHA(t, repoDir, "main")
	run(repoDir, "checkout", "-b", "merged-pr")
	os.WriteFile(filepath.Join(repoDir, "merged.txt"), []byte("merged"), 0644)
	run(repoDir, "add", "merged.txt")
	run(repoDir, "commit", "-m", "merged-pr")
	mergedSHA := getSHA(t, repoDir, "merged-pr")
	run(repoDir, "checkout", "main")

	g := graph.NewGraph("main")
	g.AddBranch("merged-pr", "main", mainSHA, mergedSHA)
	mergedWorktree := filepath.Join(t.TempDir(), "merged-worktree")
	run(repoDir, "worktree", "add", mergedWorktree, "merged-pr")
	run(repoDir, "push", "origin", "merged-pr")
	run(bareDir, "update-ref", "refs/heads/main", mergedSHA)
	run(bareDir, "update-ref", "-d", "refs/heads/merged-pr")

	sc := stcontext.NewContext(g, gitRunner, repoDir)
	result, err := Run(sc, Options{DownOnly: true})
	if err != nil {
		t.Fatalf("sync should defer worktree branch deletion, got: %v", err)
	}
	if _, exists := g.GetBranch("merged-pr"); exists {
		t.Error("merged branch should be removed from the stack graph")
	}
	if exists, _ := gitRunner.BranchExists("merged-pr"); !exists {
		t.Error("merged branch should remain while checked out in a worktree")
	}
	if len(result.DeferredBranchDeletions) != 1 || result.DeferredBranchDeletions[0] != "merged-pr" {
		t.Fatalf("deferred deletions = %v, want [merged-pr]", result.DeferredBranchDeletions)
	}

	result, err = Run(sc, Options{DownOnly: true})
	if err != nil {
		t.Fatalf("next sync should defer cleanup again, got: %v", err)
	}
	if len(result.DeferredBranchDeletions) != 1 || result.DeferredBranchDeletions[0] != "merged-pr" {
		t.Fatalf("retried deferred deletions = %v, want [merged-pr]", result.DeferredBranchDeletions)
	}

	run(repoDir, "worktree", "remove", mergedWorktree)
	result, err = Run(sc, Options{DownOnly: true})
	if err != nil {
		t.Fatalf("sync should complete pending cleanup, got: %v", err)
	}
	if exists, _ := gitRunner.BranchExists("merged-pr"); exists {
		t.Error("merged branch should be deleted after its worktree is removed")
	}
	if len(result.CompletedBranchDeletions) != 1 || result.CompletedBranchDeletions[0] != "merged-pr" {
		t.Fatalf("completed deletions = %v, want [merged-pr]", result.CompletedBranchDeletions)
	}
	if _, err := os.Stat(pendingCleanupPath(sc.GitDir())); !os.IsNotExist(err) {
		t.Fatalf("pending cleanup state should be removed, stat error: %v", err)
	}
}

func getMergeBase(t *testing.T, dir, left, right string) string {
	t.Helper()
	cmd := exec.Command("git", "merge-base", left, right)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("failed to get merge-base for %s and %s: %v", left, right, err)
	}
	return string(out[:len(out)-1])
}

func getSHA(t *testing.T, dir, ref string) string {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", ref)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("failed to get SHA for %s: %v", ref, err)
	}
	return string(out[:len(out)-1]) // trim newline
}
