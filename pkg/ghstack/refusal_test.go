package ghstack_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cpave3/staccato/pkg/ghstack"
	"github.com/cpave3/staccato/pkg/graph"
)

func TestRefusalsChangeNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		github func() *fakeGitHub
		target ghstack.Target
		want   string
	}{
		{"branch_without_a_pull_request_in_the_middle",
			func() *fakeGitHub { return newFake("a<main", "c<a") }, line("a", "b", "c"),
			"b has no open pull request, but a branch above it has one"},
		{"auto_merge",
			func() *fakeGitHub {
				f := newFake("a<main", "b<main")
				f.prs[2].AutoMerge = true
				return f
			}, line("a", "b"),
			"#2 (b) has auto-merge enabled"},
		{"queued",
			func() *fakeGitHub {
				f := newFake("a<main", "b<a")
				f.stack(7, 1, 2)
				f.queued[1] = true
				return f
			}, line("b", "a"),
			"#1 (a) is in the merge queue"},
		{"two_pull_requests_from_one_branch",
			func() *fakeGitHub {
				f := newFake("a<main", "b<a")
				f.prs[3] = &ghstack.PR{Number: 3, Head: "a", HeadSHA: "sha-a", Base: "other"}
				return f
			}, line("a", "b"),
			"a has more than one open pull request: #1, #3"},
		{"more_pull_requests_than_a_stack_holds",
			func() *fakeGitHub {
				f := newFake()
				for i := range 101 {
					n, head := i+1, fmt.Sprintf("b%d", i)
					f.prs[n] = &ghstack.PR{Number: n, Head: head, HeadSHA: "sha-" + head, Base: "main"}
				}
				return f
			}, line(names(101)...),
			"101 pull requests, but a stack on GitHub holds at most 100"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.github()
			_, err := sync(f, tc.target)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			wantWrites(t, f)
		})
	}
}

func names(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("b%d", i)
	}
	return names
}

func TestBranchesWithoutAPullRequestOnTopAreSkipped(t *testing.T) {
	// A pull request from a fork is not the branch's.
	f := newFake("a<main", "b<a", "c<b")
	f.prs[3].Fork = true
	plan, err := sync(f, line("a", "b", "c", "d"))
	wantSynced(t, f, line("a", "b", "c", "d"), err)
	wantWrites(t, f, "link main #1 #2")
	if want := []string{"c", "d"}; !slices.Equal(plan.Skipped, want) {
		t.Errorf("skipped = %v, want %v", plan.Skipped, want)
	}
}

func TestAStackWithoutPullRequestsIsLeftAlone(t *testing.T) {
	f := newFake()
	plan, err := sync(f, line("a", "b"))
	if err != nil || len(plan.PRs) != 0 || !plan.Matches() {
		t.Errorf("plan %+v, error %v; want nothing to do", plan, err)
	}
	wantWrites(t, f)
}

func TestUnpushedBranches(t *testing.T) {
	// st move made a, b into b, a. Pushing the new a would make GitHub mark
	// the pull request of b, whose base is still a, as merged.
	moved := func() ghstack.Target {
		target := line("b", "a")
		target.Branches[0].SHA = "moved-b"
		target.Branches[1].SHA = "moved-a"
		return target
	}

	t.Run("a_reversed_pull_request_is_parked_on_the_root", func(t *testing.T) {
		f := newFake("a<main", "b<a")
		f.stack(7, 1, 2)
		plan, err := sync(f, moved())
		if err == nil || !strings.Contains(err.Error(), "run 'st sync', then 'st gh-sync' again") {
			t.Errorf("error = %v, want what to run next", err)
		}
		if want := []string{"b", "a"}; !slices.Equal(plan.Unpushed, want) {
			t.Errorf("unpushed = %v, want %v", plan.Unpushed, want)
		}
		wantWrites(t, f, "unstack 7", "base #2 main")

		// Again before the push, there is nothing left to park.
		f.writes = nil
		if _, err := sync(f, moved()); err == nil {
			t.Error("a second run before the push did not fail")
		}
		wantWrites(t, f)

		// After the push the stack is linked.
		f.prs[1].HeadSHA, f.prs[2].HeadSHA = "moved-a", "moved-b"
		_, err = sync(f, moved())
		wantSynced(t, f, moved(), err)
		wantWrites(t, f, "link main #2 #1")
	})

	t.Run("based_on_a_branch_above_that_is_in_no_pull_request_of_the_stack", func(t *testing.T) {
		f := newFake("b<a")
		target := line("b")
		target.Branches[0].SHA = "moved-b"
		target.Branches[0].Above = []string{"a"}
		if _, err := sync(f, target); err == nil {
			t.Error("the run did not fail")
		}
		wantWrites(t, f, "base #1 main")
	})

	t.Run("without_a_reversed_pull_request_nothing_changes", func(t *testing.T) {
		f := newFake("a<main", "b<main")
		target := line("a", "b")
		target.Branches[1].SHA = "newer"
		_, err := sync(f, target)
		if err == nil || !strings.Contains(err.Error(), "b differs from its pull request") {
			t.Errorf("error = %v, want the branch that is not pushed", err)
		}
		wantWrites(t, f)
	})

	t.Run("a_branch_this_clone_does_not_have_is_taken_as_pushed", func(t *testing.T) {
		f := newFake("a<main", "b<main")
		target := line("a", "b")
		target.Branches[1].SHA = ""
		_, err := sync(f, target)
		wantSynced(t, f, target, err)
	})
}

func TestTargetOf(t *testing.T) {
	g := graph.NewGraph("main")
	for _, b := range [][2]string{{"a", "main"}, {"b", "a"}, {"c", "b"}, {"d", "c"}, {"e", "c"}, {"x", "a"}} {
		g.AddBranch(b[0], b[1], "", "")
	}

	t.Run("the_line_through_the_branch", func(t *testing.T) {
		target, err := ghstack.TargetOf(g, "d")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, b := range target.Branches {
			got = append(got, b.Parent+">"+b.Name)
		}
		if want := []string{"main>a", "a>b", "b>c", "c>d"}; target.Root != "main" || !slices.Equal(got, want) {
			t.Errorf("target = %s %v, want main %v", target.Root, got, want)
		}
		above := target.Branches[1].Above
		slices.Sort(above)
		if want := []string{"c", "d", "e"}; !slices.Equal(above, want) {
			t.Errorf("above b = %v, want %v", above, want)
		}
	})

	t.Run("branches_above_are_part_of_it", func(t *testing.T) {
		target, err := ghstack.TargetOf(g, "x")
		if err != nil || len(target.Branches) != 2 {
			t.Errorf("target = %+v, %v; want a and x", target, err)
		}
	})

	for _, tc := range []struct{ name, branch, want string }{
		{"a_fork_above_names_its_tips", "b", "the stack of b forks above it: name one of its tips, d, e"},
		{"the_trunk", "main", "main is the trunk: name a branch of the stack"},
		{"an_untracked_branch", "nope", "branch 'nope' is not in the stack"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ghstack.TargetOf(g, tc.branch)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}
