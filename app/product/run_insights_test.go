package product

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/7ar-chat/harness/core/insights"
	"github.com/7ar-chat/harness/core/workflows"
)

// seedRun files a workflow run owned by owner that ended in state (running: still going).
func (r *wfRig) seedRun(name, owner string, state workflows.RunState) {
	r.t.Helper()
	ctx := context.Background()
	run, err := r.store.CreateRun(ctx, workflows.Run{ProjectID: r.project, WorkflowID: "w-" + name, WorkflowName: name, Owner: owner, State: workflows.RunRunning})
	if err != nil {
		r.t.Fatal(err)
	}
	if state == workflows.RunRunning {
		return
	}
	run.State, run.FinishedAt = state, time.Now().UTC().Add(time.Second)
	if _, err := r.store.UpdateRun(ctx, *run); err != nil {
		r.t.Fatal(err)
	}
}

func TestRunInsightsOfAProjectAndOfMe(t *testing.T) {
	// Arrange
	r := newWfRig(t, false)
	r.seedRun("Deploy", "bob", workflows.RunFailed)
	r.seedRun("Deploy", "alice", workflows.RunFailed)
	r.seedRun("Deploy", "bob", workflows.RunDone)
	r.seedRun("Bug fix", "bob", workflows.RunRunning)
	base := "/api/projects/" + r.project + "/insights/runs"

	// Act
	var rep insights.RunReport
	r.into("GET", base+"?range=7d&tz=Europe/Berlin", "vic", "", 200, &rep) // a viewer may read it
	var mine insights.RunReport
	r.into("GET", "/api/me/insights/runs?range=7d", "bob", "", 200, &mine)

	// Assert
	if rep.Finished != 3 || rep.Failed != 2 || rep.Succeeded != 1 || rep.InProgress != 1 || len(rep.Days) != 7 || rep.TZ != "Europe/Berlin" {
		t.Fatalf("report %+v", rep)
	}
	if len(rep.FailingWorkflows) != 1 || rep.FailingWorkflows[0].Name != "Deploy" || rep.FailingWorkflows[0].Runs != 3 {
		t.Fatalf("failing %+v", rep.FailingWorkflows)
	}
	if mine.Finished != 2 || mine.Failed != 1 || mine.ProjectID != "" {
		t.Fatalf("mine %+v", mine)
	}
	r.into("GET", base, "carol", "", 404, nil)
	r.into("GET", base+"?range=bogus", "alice", "", 400, nil)
	r.into("GET", base+"?format=pdf", "alice", "", 400, nil)
}

func TestRunInsightsExportIsAStandaloneStaticPage(t *testing.T) {
	// Arrange
	r := newWfRig(t, false)
	r.seedRun(`<script>alert(1)</script>`, "bob", workflows.RunFailed)

	// Act
	resp := r.do("GET", "/api/projects/"+r.project+"/insights/runs?range=30d&format=html&download=1", "alice", "")
	body, _ := io.ReadAll(resp.Body)
	page := string(body)

	// Assert
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("status %d type %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "sandbox") {
		t.Fatalf("csp %q", csp)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, ".html") {
		t.Fatalf("disposition %q", cd)
	}
	if strings.Contains(page, "<script>") || !strings.Contains(page, "&lt;script&gt;") {
		t.Fatal("a workflow name was not escaped")
	}
	for _, want := range []string{"Success rate", "Failure rate", "Median duration", "Runs per day", "<svg", "prefers-color-scheme:dark", "100%"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, bad := range []string{"<link", "src=", "http://", "https://"} {
		if strings.Contains(page, bad) {
			t.Errorf("the page loads something: %q", bad)
		}
	}
}
