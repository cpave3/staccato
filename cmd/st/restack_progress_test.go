package main

import (
	"strings"
	"testing"
)

func TestRestackShowsProgressAsItGoes(t *testing.T) {
	repo, root := setupRepoWithStack(t)
	runSt(t, "new", "f1")
	repo.CreateFile("f1.txt", "f1")
	repo.AddAndCommit("f1 commit")
	runSt(t, "append", "f2")
	repo.CreateFile("f2.txt", "f2")
	repo.AddAndCommit("f2 commit")

	repo.Checkout(root)
	repo.CreateFile("trunk.txt", "trunk")
	repo.AddAndCommit("trunk advance")
	repo.Checkout("f2")

	_, stderr, err := runStStreams(t, "restack")
	if err != nil {
		t.Fatalf("st restack failed: %v\nstderr: %s", err, stderr)
	}

	assertInOrder(t, stderr, "Restacking [1/2] f1", "Restacking [2/2] f2")
}

func TestContinueShowsProgressAsItGoes(t *testing.T) {
	repo, root := setupRepoWithStack(t)
	repo.CreateFile("shared.txt", "base")
	repo.AddAndCommit("base")
	runSt(t, "new", "f1")
	repo.WriteFile("shared.txt", "f1")
	repo.AddAndCommit("f1 commit")
	runSt(t, "append", "f2")
	repo.CreateFile("f2.txt", "f2")
	repo.AddAndCommit("f2 commit")

	repo.Checkout(root)
	repo.WriteFile("shared.txt", "trunk")
	repo.AddAndCommit("trunk conflicts with f1")
	repo.Checkout("f2")

	out := runStExpectError(t, "restack")
	if !strings.Contains(out, "Restacking [1/2] f1") {
		t.Fatalf("st restack did not show f1 before the conflict:\n%s", out)
	}

	resolveConflictAndStage(t, repo, "shared.txt", "resolved")
	out = runStContinue(t)

	assertInOrder(t, out, "Restacking [2/2] f2")
}
