package insights

import (
	"sort"
	"time"

	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/workflows"
)

// Run insights: how reliably and how fast the agents' work finishes, over the factory tasks (one per role) and the
// workflow runs of a range.
//
//   - A run is a factory task or a workflow run. It counts in the range where it finished (its finish time, else its
//     last update); one still going counts as in progress when it was created before the end of the range.
//   - Succeeded: task or workflow run "done". Failed: "failed". Cancelled is neither a success nor a failure, but it
//     is a finished run: success rate = succeeded / finished, failure rate = failed / finished.
//   - Duration: from creation to finish, over finished runs.
//   - Days are cut in the caller's time zone.

// RunsInput is what ComputeRuns reads.
type RunsInput struct {
	// From is inclusive, To exclusive.
	From, To time.Time
	// Loc is the time zone of days (nil: UTC).
	Loc   *time.Location
	Tasks []factory.Task
	Runs  []workflows.Run
}

// RunReport is the answer.
type RunReport struct {
	ProjectID   string    `json:"projectId,omitempty"`
	From        time.Time `json:"from"`
	To          time.Time `json:"to"`
	TZ          string    `json:"tz"`
	GeneratedAt time.Time `json:"generatedAt"`
	RunCounts
	InProgress int `json:"inProgress"`
	// SuccessRate and FailureRate are shares of the finished runs (0 when none finished).
	SuccessRate float64 `json:"successRate"`
	FailureRate float64 `json:"failureRate"`
	// Duration* are seconds from creation to finish.
	DurationMedianSec float64 `json:"durationMedianSec"`
	DurationP90Sec    float64 `json:"durationP90Sec"`
	// RunsPerDay is the mean of finished runs per day of the range.
	RunsPerDay float64 `json:"runsPerDay"`
	// Days has one point per day of the range, quiet days included.
	Days []RunDay `json:"days"`
	// Kinds splits the counts between factory tasks ("task") and workflow runs ("workflow").
	Kinds map[string]RunCounts `json:"kinds"`
	// FailingWorkflows and FailingRoles are the five with the most failures (those with at least one).
	FailingWorkflows []FailingGroup `json:"failingWorkflows"`
	FailingRoles     []FailingGroup `json:"failingRoles"`
}

// RunCounts are finished runs by outcome.
type RunCounts struct {
	Finished  int `json:"finished"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Cancelled int `json:"cancelled"`
}

func (c *RunCounts) add(outcome string) {
	c.Finished++
	switch outcome {
	case "succeeded":
		c.Succeeded++
	case "failed":
		c.Failed++
	case "cancelled":
		c.Cancelled++
	}
}

// RunDay is one day of the range.
type RunDay struct {
	Day string `json:"day"` // YYYY-MM-DD in the zone
	RunCounts
}

// FailingGroup is a workflow or a role and how often its runs failed.
type FailingGroup struct {
	Name        string  `json:"name"`
	Runs        int     `json:"runs"` // finished
	Failed      int     `json:"failed"`
	FailureRate float64 `json:"failureRate"`
}

// item is a task or a workflow run, normalised.
type item struct {
	kind, group, outcome string // outcome "" while in progress
	created, finished    time.Time
}

func taskItem(t factory.Task) item {
	role := t.Role
	if role == "" {
		role = factory.RoleCoder
	}
	it := item{kind: "task", group: role, created: t.CreatedAt}
	switch t.State {
	case factory.StateDone:
		it.outcome = "succeeded"
	case factory.StateFailed:
		it.outcome = "failed"
	case factory.StateCancelled:
		it.outcome = "cancelled"
	}
	if it.outcome != "" {
		it.finished = firstSet(t.FinishedAt, t.UpdatedAt)
	}
	return it
}

func runItem(r workflows.Run) item {
	it := item{kind: "workflow", group: firstNonEmpty(r.WorkflowName, r.WorkflowID), created: r.CreatedAt}
	switch r.State {
	case workflows.RunDone:
		it.outcome = "succeeded"
	case workflows.RunFailed:
		it.outcome = "failed"
	case workflows.RunCancelled:
		it.outcome = "cancelled"
	}
	if it.outcome != "" {
		it.finished = firstSet(r.FinishedAt, r.UpdatedAt)
	}
	return it
}

func firstSet(a, b time.Time) time.Time {
	if !a.IsZero() {
		return a
	}
	return b
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ComputeRuns computes the run report of in.
func ComputeRuns(in RunsInput) RunReport {
	loc := in.Loc
	if loc == nil {
		loc = time.UTC
	}
	rep := RunReport{From: in.From, To: in.To, TZ: loc.String(), Kinds: map[string]RunCounts{}, Days: []RunDay{},
		FailingWorkflows: []FailingGroup{}, FailingRoles: []FailingGroup{}}
	items := make([]item, 0, len(in.Tasks)+len(in.Runs))
	for _, t := range in.Tasks {
		if t.ParentID != "" { // a delegated sub-task is part of its parent's run
			continue
		}
		items = append(items, taskItem(t))
	}
	for _, r := range in.Runs {
		if r.ParentRunID != "" { // a subworkflow is a step of its parent run
			continue
		}
		items = append(items, runItem(r))
	}

	// The days of the range, in the zone.
	dayIndex := map[string]int{}
	for d := in.From.In(loc); d.Before(in.To) && len(rep.Days) < MaxDays+1; d = nextDay(d, loc) {
		key := d.Format("2006-01-02")
		dayIndex[key] = len(rep.Days)
		rep.Days = append(rep.Days, RunDay{Day: key})
	}

	groups := map[string]map[string]*FailingGroup{"task": {}, "workflow": {}}
	var durations []float64
	for _, it := range items {
		if it.outcome == "" {
			if it.created.Before(in.To) {
				rep.InProgress++
			}
			continue
		}
		if it.finished.Before(in.From) || !it.finished.Before(in.To) {
			continue
		}
		rep.RunCounts.add(it.outcome)
		k := rep.Kinds[it.kind]
		k.add(it.outcome)
		rep.Kinds[it.kind] = k
		if i, ok := dayIndex[it.finished.In(loc).Format("2006-01-02")]; ok {
			rep.Days[i].add(it.outcome)
		}
		if d := it.finished.Sub(it.created).Seconds(); d >= 0 && !it.created.IsZero() {
			durations = append(durations, d)
		}
		g := groups[it.kind][it.group]
		if g == nil {
			g = &FailingGroup{Name: it.group}
			groups[it.kind][it.group] = g
		}
		g.Runs++
		if it.outcome == "failed" {
			g.Failed++
		}
	}
	if rep.Finished > 0 {
		rep.SuccessRate = float64(rep.Succeeded) / float64(rep.Finished)
		rep.FailureRate = float64(rep.Failed) / float64(rep.Finished)
	}
	rep.DurationMedianSec = Percentile(durations, 0.5)
	rep.DurationP90Sec = Percentile(durations, 0.9)
	if n := len(rep.Days); n > 0 {
		rep.RunsPerDay = float64(rep.Finished) / float64(n)
	}
	rep.FailingWorkflows = topFailing(groups["workflow"])
	rep.FailingRoles = topFailing(groups["task"])
	return rep
}

func nextDay(d time.Time, loc *time.Location) time.Time {
	return time.Date(d.Year(), d.Month(), d.Day()+1, 0, 0, 0, 0, loc)
}

// topFailing keeps the groups with a failure: the most failures first, then the highest rate, then the name.
func topFailing(m map[string]*FailingGroup) []FailingGroup {
	out := []FailingGroup{}
	for _, g := range m {
		if g.Failed == 0 {
			continue
		}
		g.FailureRate = float64(g.Failed) / float64(g.Runs)
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Failed != b.Failed {
			return a.Failed > b.Failed
		}
		if a.FailureRate != b.FailureRate {
			return a.FailureRate > b.FailureRate
		}
		return a.Name < b.Name
	})
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}
