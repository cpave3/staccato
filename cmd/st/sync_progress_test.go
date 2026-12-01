package main

import (
	"strings"
	"testing"
)

// setupPushedStack makes root -> f1 -> f2, pushed to origin, with f2 checked out.
func setupPushedStack(t *testing.T) {
	t.Helper()
	repo, root := setupRepoWithStack(t)
	if err := repo.AddRemote(); err != nil {
		t.Fatalf("AddRemote: %v", err)
	}
	repo.RunGit("push", "-u", "origin", root)
	runSt(t, "new", "f1")
	repo.CreateFile("f1.txt", "f1")
	repo.AddAndCommit("f1 commit")
	runSt(t, "append", "f2")
	repo.CreateFile("f2.txt", "f2")
	repo.AddAndCommit("f2 commit")
}

// assertInOrder fails unless each of lines appears in out, in the given order.
func assertInOrder(t *testing.T, out string, lines ...string) {
	t.Helper()
	rest := out
	for _, line := range lines {
		i := strings.Index(rest, line)
		if i < 0 {
			t.Fatalf("missing %q (or out of order) in:\n%s", line, out)
		}
		rest = rest[i+len(line):]
	}
}

func TestSyncShowsProgressAsItGoes(t *testing.T) {
	setupPushedStack(t)

	_, stderr, err := runStStreams(t, "sync")
	if err != nil {
		t.Fatalf("st sync failed: %v\nstderr: %s", err, stderr)
	}

	assertInOrder(t, stderr,
		"Fetching from remote...",
		"Checking 2 branch(es) for merges...",
		"Restacking [1/2] f1",
		"Restacking [2/2] f2",
		"Pushing [1/2] f1",
		"Pushing [2/2] f2",
	)
}

func TestSyncDownShowsRestackProgressButNoPushes(t *testing.T) {
	setupPushedStack(t)

	_, stderr, err := runStStreams(t, "sync", "--down")
	if err != nil {
		t.Fatalf("st sync --down failed: %v\nstderr: %s", err, stderr)
	}

	assertInOrder(t, stderr, "Restacking [1/2] f1", "Restacking [2/2] f2")
	if strings.Contains(stderr, "Pushing") {
		t.Errorf("st sync --down printed a push:\n%s", stderr)
	}
}

func TestSyncJSONKeepsProgressOffStdout(t *testing.T) {
	setupPushedStack(t)

	stdout, stderr, err := runStStreams(t, "sync", "--json")
	if err != nil {
		t.Fatalf("st sync --json failed: %v\nstderr: %s", err, stderr)
	}
	if strings.Contains(stdout, "Pushing") || strings.Contains(stdout, "Fetching") {
		t.Errorf("progress leaked onto stdout:\n%s", stdout)
	}
	assertInOrder(t, stderr, "Pushing [1/2] f1", "Pushing [2/2] f2")
}
