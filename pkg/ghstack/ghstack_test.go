package ghstack_test

import (
	"testing"
)

func TestAMatchingStackIsLeftAlone(t *testing.T) {
	t.Run("same_branches_and_order", func(t *testing.T) {
		f := newFake("a<main", "b<a")
		f.stack(7, 1, 2)
		plan, err := sync(f, line("a", "b"))
		if err != nil || !plan.Matches() {
			t.Errorf("plan %+v, error %v; want a match", plan, err)
		}
		wantWrites(t, f)
	})

	t.Run("with_a_merged_pull_request_at_the_bottom", func(t *testing.T) {
		f := newFake("gone<main", "a<main", "b<a")
		f.state[1] = "merged"
		f.stack(7, 1, 2, 3)
		_, err := sync(f, line("a", "b"))
		wantSynced(t, f, line("a", "b"), err)
		wantWrites(t, f)
	})

	t.Run("a_lone_pull_request_in_no_stack", func(t *testing.T) {
		f := newFake("a<main")
		_, err := sync(f, line("a"))
		wantSynced(t, f, line("a"), err)
		wantWrites(t, f)
	})

	t.Run("unpushed_commits_do_not_matter_to_a_match", func(t *testing.T) {
		f := newFake("a<main", "b<a")
		f.stack(7, 1, 2)
		target := line("a", "b")
		target.Branches[1].SHA = "newer"
		_, err := sync(f, target)
		wantSynced(t, f, target, err)
		wantWrites(t, f)
	})
}

func TestPullRequestsInNoStackAreLinked(t *testing.T) {
	f := newFake("b<main", "a<main")
	_, err := sync(f, line("a", "b"))
	wantSynced(t, f, line("a", "b"), err)
	wantWrites(t, f, "link main #2 #1")
	if f.prs[1].Base != "a" {
		t.Errorf("base of b = %s, want a", f.prs[1].Base)
	}
}

func TestNewPullRequestsOnTopAreAppended(t *testing.T) {
	t.Run("to_the_stack", func(t *testing.T) {
		f := newFake("a<main", "b<a", "c<main")
		f.stack(7, 1, 2)
		_, err := sync(f, line("a", "b", "c"))
		wantSynced(t, f, line("a", "b", "c"), err)
		wantWrites(t, f, "append 7 #3")
	})

	t.Run("to_a_stack_whose_bottom_was_merged", func(t *testing.T) {
		f := newFake("gone<main", "a<main", "b<a", "c<b")
		f.state[1] = "merged"
		f.stack(7, 1, 2, 3)
		_, err := sync(f, line("a", "b", "c"))
		wantSynced(t, f, line("a", "b", "c"), err)
		wantWrites(t, f, "append 7 #4")
	})

	t.Run("not_by_a_number_that_is_also_a_branch", func(t *testing.T) {
		// gh stack link takes such a number for the branch, and pushes it.
		f := newFake("a<main", "b<a", "c<b")
		f.stack(7, 1, 2)
		target := line("a", "b", "c")
		target.IsLocalBranch = func(name string) bool { return name == "7" }
		_, err := sync(f, target)
		wantSynced(t, f, target, err)
		wantWrites(t, f, "unstack 7", "link main #1 #2 #3")
	})
}
