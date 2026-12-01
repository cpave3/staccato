package ghstack_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cpave3/staccato/pkg/ghstack"
)

// fakeGitHub is a GitHub in memory, behind the rules of gh-stack v0.3.0: a
// stack only grows at its top, unstacking leaves merged and queued pull
// requests, and a stacked pull request keeps its base. It logs every write.
type fakeGitHub struct {
	prs    map[int]*ghstack.PR
	state  map[int]string // merged or closed; open when absent
	queued map[int]bool
	stacks []*ghstack.Stack
	writes []string

	failLink error
	// stuck pull requests stay in their stack when it is unstacked.
	stuck map[int]bool
	// ignoreBases makes link leave the bases alone, and succeed.
	ignoreBases bool
}

// newFake opens one pull request per "head<base" pair, numbered from 1.
func newFake(prs ...string) *fakeGitHub {
	f := &fakeGitHub{prs: map[int]*ghstack.PR{}, state: map[int]string{}, queued: map[int]bool{}, stuck: map[int]bool{}}
	for i, pr := range prs {
		head, base, _ := strings.Cut(pr, "<")
		n := i + 1
		f.prs[n] = &ghstack.PR{Number: n, Head: head, HeadSHA: "sha-" + head, Base: base,
			URL: fmt.Sprintf("https://github.com/o/r/pull/%d", n)}
	}
	return f
}

// stack puts pull requests into a stack, as someone else would have.
func (f *fakeGitHub) stack(number int, prs ...int) {
	s := &ghstack.Stack{Number: number}
	for _, n := range prs {
		s.PRs = append(s.PRs, ghstack.StackPR{Number: n})
	}
	f.stacks = append(f.stacks, s)
}

func (f *fakeGitHub) log(format string, args ...any) {
	f.writes = append(f.writes, fmt.Sprintf(format, args...))
}

func (f *fakeGitHub) OpenPRs() ([]ghstack.PR, error) {
	var open []ghstack.PR
	for n, pr := range f.prs {
		if f.state[n] == "" {
			open = append(open, *pr)
		}
	}
	return open, nil
}

func (f *fakeGitHub) Queued(numbers []int) (map[int]bool, error) {
	queued := map[int]bool{}
	for _, n := range numbers {
		queued[n] = f.queued[n]
	}
	return queued, nil
}

func (f *fakeGitHub) StackOf(pr int) (*ghstack.Stack, error) {
	s := f.find(pr)
	if s == nil {
		return nil, nil
	}
	seen := ghstack.Stack{Number: s.Number}
	for _, member := range s.PRs {
		member.Head = f.prs[member.Number].Head
		member.Merged = f.state[member.Number] == "merged"
		member.Closed = f.state[member.Number] == "closed"
		seen.PRs = append(seen.PRs, member)
	}
	return &seen, nil
}

func (f *fakeGitHub) find(pr int) *ghstack.Stack {
	for _, s := range f.stacks {
		if slices.ContainsFunc(s.PRs, func(m ghstack.StackPR) bool { return m.Number == pr }) {
			return s
		}
	}
	return nil
}

func (f *fakeGitHub) Unstack(number int) error {
	f.log("unstack %d", number)
	for i, s := range f.stacks {
		if s.Number != number {
			continue
		}
		s.PRs = slices.DeleteFunc(s.PRs, func(m ghstack.StackPR) bool {
			return f.state[m.Number] != "merged" && !f.queued[m.Number] && !f.stuck[m.Number]
		})
		if len(s.PRs) == 0 {
			f.stacks = slices.Delete(f.stacks, i, i+1)
		}
		return nil
	}
	return fmt.Errorf("stack #%d not found on GitHub", number)
}

func (f *fakeGitHub) Link(base string, urls []string) error {
	f.log("link %s %s", base, strings.Join(shorten(urls), " "))
	if f.failLink != nil {
		return f.failLink
	}
	if len(urls) < 2 {
		return fmt.Errorf("a stack needs two pull requests")
	}
	prs := numbers(urls)
	for _, n := range prs {
		if s := f.find(n); s != nil {
			return fmt.Errorf("#%d is in stack %d", n, s.Number)
		}
		if err := f.eligible(n); err != nil {
			return err
		}
	}
	f.setBases(base, prs)
	next := 1
	for _, s := range f.stacks {
		next = max(next, s.Number+1)
	}
	f.stack(next+100, prs...)
	return nil
}

func (f *fakeGitHub) Append(number int, urls []string) error {
	f.log("append %d %s", number, strings.Join(shorten(urls), " "))
	for _, s := range f.stacks {
		if s.Number != number {
			continue
		}
		prs := numbers(urls)
		for _, n := range prs {
			if f.find(n) != nil {
				return fmt.Errorf("#%d is in a stack", n)
			}
			if err := f.eligible(n); err != nil {
				return err
			}
		}
		f.setBases(f.prs[s.PRs[len(s.PRs)-1].Number].Head, prs)
		for _, n := range prs {
			s.PRs = append(s.PRs, ghstack.StackPR{Number: n})
		}
		return nil
	}
	return fmt.Errorf("stack #%d no longer exists", number)
}

func (f *fakeGitHub) SetBase(pr int, base string) error {
	f.log("base #%d %s", pr, base)
	if f.find(pr) != nil {
		return fmt.Errorf("cannot update the base of #%d while stacked", pr)
	}
	f.prs[pr].Base = base
	return nil
}

func (f *fakeGitHub) setBases(base string, prs []int) {
	for _, n := range prs {
		if !f.ignoreBases {
			f.prs[n].Base = base
		}
		base = f.prs[n].Head
	}
}

func (f *fakeGitHub) eligible(n int) error {
	if f.state[n] != "" || f.queued[n] || f.prs[n].AutoMerge {
		return fmt.Errorf("#%d cannot be added to a stack", n)
	}
	return nil
}

func shorten(urls []string) []string {
	short := make([]string, len(urls))
	for i, u := range urls {
		short[i] = "#" + u[strings.LastIndex(u, "/")+1:]
	}
	return short
}

func numbers(urls []string) []int {
	ns := make([]int, len(urls))
	for i, u := range shorten(urls) {
		ns[i], _ = strconv.Atoi(u[1:])
	}
	return ns
}

// line is st's stack: branches on main, bottom up, all of them pushed.
func line(branches ...string) ghstack.Target {
	t := ghstack.Target{Root: "main"}
	parent := "main"
	for i, name := range branches {
		t.Branches = append(t.Branches, ghstack.Branch{
			Name: name, Parent: parent, SHA: "sha-" + name, Above: branches[i+1:],
		})
		parent = name
	}
	return t
}

// sync does what st gh-sync does, and returns the plan with the error.
func sync(f *fakeGitHub, t ghstack.Target) (ghstack.Plan, error) {
	st, err := ghstack.Read(f, t)
	if err != nil {
		return ghstack.Plan{}, err
	}
	plan, err := ghstack.MakePlan(t, st)
	if err != nil {
		return plan, err
	}
	return plan, ghstack.Apply(f, t, plan, func(ghstack.Step) {})
}

func wantWrites(t *testing.T, f *fakeGitHub, want ...string) {
	t.Helper()
	if !slices.Equal(f.writes, want) {
		t.Errorf("writes = %q, want %q", f.writes, want)
	}
}

// wantSynced checks that a run succeeded and that the next has nothing to do.
func wantSynced(t *testing.T, f *fakeGitHub, target ghstack.Target, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	before := len(f.writes)
	plan, err := sync(f, target)
	if err != nil || !plan.Matches() || len(f.writes) != before {
		t.Errorf("a second run: plan %+v, writes %q, error %v; want nothing to do", plan, f.writes[before:], err)
	}
}
