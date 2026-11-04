package sync

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	stcontext "github.com/cpave3/staccato/pkg/context"
	"github.com/cpave3/staccato/pkg/graph"
)

// TestSyncReportsProgressForEachBranch checks that Run announces each step,
// and each branch within a step, before it starts, so that a long sync shows
// where it is up to.
func TestSyncReportsProgressForEachBranch(t *testing.T) {
	repoDir, bareDir, gitRunner := initRepoWithRemote(t)
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	// main -> f1 -> f2 -> f3, all pushed
	g := graph.NewGraph("main")
	parent := "main"
	for _, name := range []string{"f1", "f2", "f3"} {
		base := getSHA(t, repoDir, parent)
		run(repoDir, "checkout", "-b", name)
		os.WriteFile(filepath.Join(repoDir, name+".txt"), []byte(name), 0644)
		run(repoDir, "add", ".")
		run(repoDir, "commit", "-m", name)
		run(repoDir, "push", "origin", name)
		g.AddBranch(name, parent, base, getSHA(t, repoDir, name))
		parent = name
	}

	// Advance trunk on origin so there is something to restack onto
	advanceDir := filepath.Join(t.TempDir(), "adv")
	run(filepath.Dir(advanceDir), "clone", bareDir, "adv")
	run(advanceDir, "config", "user.email", "test@test.com")
	run(advanceDir, "config", "user.name", "Test User")
	os.WriteFile(filepath.Join(advanceDir, "trunk.txt"), []byte("new"), 0644)
	run(advanceDir, "add", ".")
	run(advanceDir, "commit", "-m", "trunk advance")
	run(advanceDir, "push", "origin", "main")

	var got []Progress
	sc := stcontext.NewContext(g, gitRunner, repoDir)
	if _, err := Run(sc, Options{Progress: func(p Progress) { got = append(got, p) }}); err != nil {
		t.Fatalf("sync failed: %v", err)
	}

	want := []Progress{
		{Step: StepFetch},
		{Step: StepDetectMerged, Total: 3},
		{Step: StepRestack, Branch: "f1", Index: 1, Total: 3},
		{Step: StepRestack, Branch: "f2", Index: 2, Total: 3},
		{Step: StepRestack, Branch: "f3", Index: 3, Total: 3},
		{Step: StepPush, Branch: "f1", Index: 1, Total: 3},
		{Step: StepPush, Branch: "f2", Index: 2, Total: 3},
		{Step: StepPush, Branch: "f3", Index: 3, Total: 3},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("progress events:\n got: %+v\nwant: %+v", got, want)
	}
}

// TestSyncProgressCountsOnlyTheBranchesItChecks: a branch of the graph that this
// clone does not have is not checked for a merge, so it is not counted.
func TestSyncProgressCountsOnlyTheBranchesItChecks(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		repoDir, _, gitRunner := initRepoWithRemote(t)
		base := getSHA(t, repoDir, "main")
		if err := gitRunner.CreateAndCheckoutBranch("here"); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "-C", repoDir, "push", "origin", "here", "here:elsewhere").CombinedOutput(); err != nil {
			t.Fatalf("git push failed: %v\n%s", err, out)
		}
		g := graph.NewGraph("main")
		g.AddBranch("here", "main", base, base)
		g.AddBranch("elsewhere", "main", base, base)

		checked := -1
		sc := stcontext.NewContext(g, gitRunner, repoDir)
		_, err := Run(sc, Options{DryRun: dryRun, DownOnly: true, Progress: func(p Progress) {
			if p.Step == StepDetectMerged {
				checked = p.Total
			}
		}})
		if err != nil {
			t.Fatalf("sync (dry run %v) failed: %v", dryRun, err)
		}
		if checked != 1 {
			t.Errorf("dry run %v: branches checked = %d, want 1", dryRun, checked)
		}
	}
}
