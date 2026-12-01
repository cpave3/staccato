package ghstack_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cpave3/staccato/pkg/ghstack"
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

func TestAStackThatDiffersIsRebuilt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prs    []string
		stacks map[int][]int
		state  map[int]string
		target []string
		writes []string
	}{
		{"reordered", []string{"a<main", "b<a", "c<b"}, map[int][]int{7: {1, 2, 3}}, nil,
			[]string{"b", "c", "a"}, []string{"unstack 7", "link main #2 #3 #1"}},
		{"inserted", []string{"a<main", "b<a", "new<a"}, map[int][]int{7: {1, 2}}, nil,
			[]string{"a", "new", "b"}, []string{"unstack 7", "link main #1 #3 #2"}},
		{"removed", []string{"a<main", "b<a", "c<b"}, map[int][]int{7: {1, 2, 3}}, nil,
			[]string{"a", "c"}, []string{"unstack 7", "link main #1 #3"}},
		{"wrong_base", []string{"a<main", "b<main"}, map[int][]int{7: {1, 2}}, nil,
			[]string{"a", "b"}, []string{"unstack 7", "link main #1 #2"}},
		{"in_two_stacks", []string{"a<main", "b<a", "c<main", "d<c"}, map[int][]int{7: {1, 2}, 8: {3, 4}}, nil,
			[]string{"a", "b", "c", "d"}, []string{"unstack 7", "unstack 8", "link main #1 #2 #3 #4"}},
		{"closed_pull_request_inside", []string{"a<main", "shut<a", "b<a"}, map[int][]int{7: {1, 2, 3}}, map[int]string{2: "closed"},
			[]string{"a", "b"}, []string{"unstack 7", "link main #1 #3"}},
		{"reordered_above_a_merged_one", []string{"gone<main", "a<main", "b<a"}, map[int][]int{7: {1, 2, 3}}, map[int]string{1: "merged"},
			[]string{"b", "a"}, []string{"unstack 7", "link main #3 #2"}},
		{"down_to_one", []string{"a<main", "b<a"}, map[int][]int{7: {1, 2}}, nil,
			[]string{"b"}, []string{"unstack 7", "base #2 main"}},
		{"down_to_one_with_the_right_base", []string{"a<main", "b<a"}, map[int][]int{7: {1, 2}}, nil,
			[]string{"a"}, []string{"unstack 7"}},
		{"lone_with_a_wrong_base", []string{"a<old"}, nil, nil,
			[]string{"a"}, []string{"base #1 main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(tc.prs...)
			for n, members := range tc.stacks {
				f.stack(n, members...)
			}
			for n, state := range tc.state {
				f.state[n] = state
			}
			_, err := sync(f, line(tc.target...))
			wantWrites(t, f, tc.writes...)
			wantSynced(t, f, line(tc.target...), err)
		})
	}
}

func TestPullRequestsThatLeaveAStackAreNamed(t *testing.T) {
	f := newFake("gone<main", "a<main", "b<a", "c<b")
	f.state[1] = "merged"
	f.stack(7, 1, 2, 3, 4)
	plan, err := sync(f, line("a", "c"))
	wantSynced(t, f, line("a", "c"), err)
	want := []ghstack.Leaving{{Number: 3, Head: "b", Base: "a", Stack: 7}}
	if !slices.Equal(plan.Leaving, want) {
		t.Errorf("leaving = %+v, want %+v", plan.Leaving, want)
	}
	if f.prs[3].Base != "a" {
		t.Errorf("base of b = %s, want it kept", f.prs[3].Base)
	}
}

func TestARunThatStoppedHalfwayIsFinishedByTheNext(t *testing.T) {
	f := newFake("a<main", "b<a")
	f.stack(7, 1, 2)
	f.failLink = errors.New("HTTP 502")
	_, err := sync(f, line("b", "a"))
	if err == nil || !strings.Contains(err.Error(), "HTTP 502") ||
		!strings.Contains(err.Error(), "#2, #1 are not linked into a stack now: run 'st gh-sync' again") {
		t.Errorf("error = %v, want why and what to do", err)
	}

	f.failLink, f.writes = nil, nil
	_, err = sync(f, line("b", "a"))
	wantSynced(t, f, line("b", "a"), err)
	wantWrites(t, f, "link main #2 #1")
}

func TestAPullRequestStuckInItsStackStopsTheRun(t *testing.T) {
	f := newFake("a<main", "b<a")
	f.stack(7, 1, 2)
	f.stuck[2] = true
	_, err := sync(f, line("b", "a"))
	if err == nil || !strings.Contains(err.Error(), "#2 (b) is still in stack 7") {
		t.Errorf("error = %v, want the pull request that is stuck", err)
	}
	wantWrites(t, f, "unstack 7")
}

func TestAnUnchangedBaseAfterLinkingIsAnError(t *testing.T) {
	// gh stack link only warns about a base it could not change.
	f := newFake("a<main", "b<main")
	f.ignoreBases = true
	_, err := sync(f, line("a", "b"))
	if err == nil || !strings.Contains(err.Error(), "#2 (b) has the base main instead of a") {
		t.Errorf("error = %v, want the wrong base", err)
	}
}
