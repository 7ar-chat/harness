package mcpserver

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/7ar-chat/harness/core/work"
)

// fakeWork is a work.Service with a few items and scripted refusals.
type fakeWork struct {
	mu      sync.Mutex
	items   []work.Item
	details map[string]work.Detail
	// check is what Check finds for any draft; Create blocks with it unless acknowledged with its token.
	check work.CheckResult
	// actErr, when set, is what Act returns.
	actErr error
	// calls records every call as "Method actor-login actor-channel".
	calls   []string
	filters []work.Filter
	drafts  []work.Draft
	acts    []work.Action
}

var t0 = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

func newFakeWork() *fakeWork {
	f := &fakeWork{details: map[string]work.Detail{}}
	f.items = []work.Item{
		{Kind: work.KindTask, ID: "t1", ProjectID: "p1", ProjectName: "api", Title: "Add rate limits", Owner: "alice", Via: "web",
			State: work.StateRunning, Summary: "writing the middleware", URL: "https://7ar.test/#/tasks/t1", UpdatedAt: t0},
		{Kind: work.KindSession, ID: "s1", ProjectID: "p2", ProjectName: "web", Title: "Fix the login page", Owner: "bob", Via: "mcp",
			State: work.StateNeedsYou, Need: &work.Need{Kind: work.NeedApproval, Tool: "bash", Input: "npm test", Remote: true},
			URL: "https://7ar.test/#/t/s1", UpdatedAt: t0},
		{Kind: work.KindTask, ID: "t2", ProjectID: "p1", ProjectName: "api", Title: "Merge the cache PR", Owner: "alice",
			State: work.StateNeedsYou, Need: &work.Need{Kind: work.NeedMerge, Remote: false, RemoteWhy: "merges are web-only"},
			PR: &work.PR{Number: 12, URL: "https://github.com/x/api/pull/12", State: "open"}, URL: "https://7ar.test/#/tasks/t2", UpdatedAt: t0},
	}
	f.details["task/t2"] = work.Detail{Item: f.items[2], Spec: "Cache the user lookups.", Recent: []string{"alice: started", "agent: opened #12"},
		Actions: []work.ActionKind{work.ActCancel}}
	return f
}

func (f *fakeWork) note(m string, a work.Actor) {
	f.calls = append(f.calls, fmt.Sprintf("%s %s %s", m, a.Login, a.Channel))
}

func (f *fakeWork) List(_ context.Context, a work.Actor, flt work.Filter) ([]work.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("List", a)
	f.filters = append(f.filters, flt)
	var out []work.Item
	for _, it := range f.items {
		if len(flt.States) > 0 && !contains(flt.States, it.State) {
			continue
		}
		if flt.Owner != "" && it.Owner != flt.Owner {
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

func contains[T comparable](xs []T, x T) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func (f *fakeWork) Get(_ context.Context, a work.Actor, ref work.Ref) (work.Detail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Get", a)
	if d, ok := f.details[string(ref.Kind)+"/"+ref.ID]; ok {
		return d, nil
	}
	if ref.ID == "secret" {
		return work.Detail{}, work.ErrForbidden
	}
	return work.Detail{}, work.ErrNotFound
}

func (f *fakeWork) Check(_ context.Context, a work.Actor, d work.Draft) (work.CheckResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Check", a)
	f.drafts = append(f.drafts, d)
	if d.ProjectID == "nope" {
		return work.CheckResult{}, fmt.Errorf("%w: unknown project", work.ErrInvalid)
	}
	return f.check, nil
}

func (f *fakeWork) Create(_ context.Context, a work.Actor, d work.Draft) (work.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Create", a)
	f.drafts = append(f.drafts, d)
	if f.check.Blocking() && d.Acknowledged != f.check.Token {
		return work.Item{}, &work.RelatedError{Result: f.check}
	}
	return work.Item{Kind: d.Kind, ID: "new1", ProjectID: d.ProjectID, Title: d.Title, Owner: a.Login, Via: string(a.Channel),
		State: work.StateQueued, URL: "https://7ar.test/#/tasks/new1"}, nil
}

func (f *fakeWork) Act(_ context.Context, a work.Actor, ref work.Ref, act work.Action) (work.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Act", a)
	f.acts = append(f.acts, act)
	if f.actErr != nil {
		return work.Item{}, f.actErr
	}
	for _, it := range f.items {
		if it.Kind == ref.Kind && it.ID == ref.ID {
			it.State, it.Need = work.StateRunning, nil
			return it, nil
		}
	}
	return work.Item{}, work.ErrNotFound
}

var _ work.Service = (*fakeWork)(nil)
