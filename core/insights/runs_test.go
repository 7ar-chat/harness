package insights_test

import (
	"testing"
	"time"

	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/insights"
	"github.com/7ar-chat/harness/core/workflows"
)

func task(id, role string, st factory.State, h0, h1 int) factory.Task {
	t := factory.Task{ID: id, Role: role, State: st, CreatedAt: at(h0), UpdatedAt: at(h1)}
	if st.Terminal() {
		t.FinishedAt = at(h1)
	}
	return t
}

func wfRun(id, name string, st workflows.RunState, h0, h1 int) workflows.Run {
	r := workflows.Run{ID: id, WorkflowName: name, State: st, CreatedAt: at(h0), UpdatedAt: at(h1)}
	if st == workflows.RunDone || st == workflows.RunFailed || st == workflows.RunCancelled {
		r.FinishedAt = at(h1)
	}
	return r
}

func TestRunInsightsCountOutcomesRatesAndDurations(t *testing.T) {
	// Arrange: 10 finished runs in the range (durations 1..10 h), 2 going, 1 finished before the range, 1 sub-task.
	in := insights.RunsInput{From: from, To: to, Loc: time.UTC}
	in.Tasks = []factory.Task{
		task("t1", "", factory.StateDone, 0, 1),
		task("t2", "", factory.StateFailed, 0, 2),
		task("t3", "reviewer", factory.StateFailed, 24, 27),
		task("t4", "reviewer", factory.StateDone, 24, 28),
		task("t5", "", factory.StateCancelled, 24, 29),
		task("t6", "", factory.StateRunning, 30, 30),
		{ID: "old", State: factory.StateFailed, CreatedAt: from.Add(-48 * time.Hour), FinishedAt: from.Add(-time.Hour)},
		{ID: "sub", ParentID: "t1", State: factory.StateFailed, CreatedAt: at(0), FinishedAt: at(1)},
	}
	in.Runs = []workflows.Run{
		wfRun("r1", "Deploy", workflows.RunFailed, 48, 54),
		wfRun("r2", "Deploy", workflows.RunFailed, 48, 55),
		wfRun("r3", "Deploy", workflows.RunDone, 48, 56),
		wfRun("r4", "Bug fix", workflows.RunFailed, 48, 57),
		wfRun("r5", "Bug fix", workflows.RunDone, 48, 58),
		wfRun("r6", "Bug fix", workflows.RunPaused, 48, 58),
		{ID: "child", ParentRunID: "r1", WorkflowName: "Deploy", State: workflows.RunFailed, CreatedAt: at(48), FinishedAt: at(49)},
	}

	// Act
	rep := insights.ComputeRuns(in)

	// Assert
	if rep.Finished != 10 || rep.Succeeded != 4 || rep.Failed != 5 || rep.Cancelled != 1 || rep.InProgress != 2 {
		t.Fatalf("counts %+v, in progress %d", rep.RunCounts, rep.InProgress)
	}
	if rep.SuccessRate != 0.4 || rep.FailureRate != 0.5 {
		t.Fatalf("rates %v / %v", rep.SuccessRate, rep.FailureRate)
	}
	// durations: 1,2,3,4,5 h (tasks) and 6,7,8,9,10 h (workflows)
	if rep.DurationMedianSec != 5*3600 || rep.DurationP90Sec != 9*3600 {
		t.Fatalf("durations %v / %v", rep.DurationMedianSec, rep.DurationP90Sec)
	}
	if len(rep.Days) != 30 || rep.Days[0].Finished != 2 || rep.Days[1].Finished != 3 || rep.Days[2].Finished != 5 || rep.Days[2].Failed != 3 {
		t.Fatalf("days %+v", rep.Days[:3])
	}
	if rep.RunsPerDay != 10.0/30 {
		t.Fatalf("runs per day %v", rep.RunsPerDay)
	}
	if k := rep.Kinds["workflow"]; k.Finished != 5 || k.Failed != 3 {
		t.Fatalf("workflow kind %+v", k)
	}
	if fw := rep.FailingWorkflows; len(fw) != 2 || fw[0].Name != "Deploy" || fw[0].Failed != 2 || fw[0].Runs != 3 || fw[1].Name != "Bug fix" || fw[1].FailureRate != 0.5 {
		t.Fatalf("failing workflows %+v", fw)
	}
	// coder: 1 failed of 3 finished; reviewer: 1 of 2, a higher rate, so first
	if fr := rep.FailingRoles; len(fr) != 2 || fr[0].Name != "reviewer" || fr[1].Name != factory.RoleCoder || fr[1].Runs != 3 {
		t.Fatalf("failing roles %+v", fr)
	}
}

func TestRunInsightsCutDaysInTheZoneAndHandleAnEmptyRange(t *testing.T) {
	// Arrange
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	f := time.Date(2026, 11, 1, 0, 0, 0, 0, tokyo)
	in := insights.RunsInput{From: f, To: f.AddDate(0, 0, 2), Loc: tokyo,
		Tasks: []factory.Task{{ID: "a", State: factory.StateDone, CreatedAt: f.Add(20 * time.Hour), FinishedAt: f.Add(23 * time.Hour)}}} // 14:00 UTC, still 1 Nov in Tokyo

	// Act
	rep := insights.ComputeRuns(in)
	empty := insights.ComputeRuns(insights.RunsInput{From: from, To: from.AddDate(0, 0, 1)})

	// Assert
	if len(rep.Days) != 2 || rep.Days[0].Day != "2026-11-01" || rep.Days[0].Succeeded != 1 || rep.TZ != "Asia/Tokyo" {
		t.Fatalf("days %+v tz %s", rep.Days, rep.TZ)
	}
	if empty.Finished != 0 || empty.SuccessRate != 0 || empty.DurationMedianSec != 0 || len(empty.Days) != 1 || empty.FailingRoles == nil || empty.FailingWorkflows == nil {
		t.Fatalf("empty %+v", empty)
	}
}
