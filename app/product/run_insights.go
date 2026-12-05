package product

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"net/http"
	"time"

	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/insights"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/workflows"
)

// Run insights: success and failure rates, durations, runs per day and what fails most, over the factory tasks and
// workflow runs of a range (the definitions are in core/insights/runs.go).
//
//	GET /api/projects/{pid}/insights/runs?range=7d|30d|90d|FROM..TO&tz=&format=json|html[&download=1]  (project viewer+)
//	GET /api/me/insights/runs?range=&tz=&format=json|html[&download=1]                                  (the caller's own)
//
// format=html is a standalone page (inline CSS and SVG, no script, no request) served under a CSP that lets nothing
// run or load. The workflow runs read are the 1000 most recent. Without a factory and a workflow store: 501.

const maxRunsForInsights = 1000

func (s *server) routeRunInsights() {
	if s.factory() == nil && s.opt.Workflows == nil {
		return
	}
	s.Route("GET /projects/{pid}/insights/runs", s.projectRunInsights)
	s.Route("GET /me/insights/runs", s.myRunInsights)
}

// computeRunInsights loads the tasks and runs of a project (or, with projectID "", those user owns) and computes the report.
func (s *server) computeRunInsights(ctx context.Context, projectID, user string, from, to time.Time, loc *time.Location) (insights.RunReport, error) {
	in := insights.RunsInput{From: from, To: to, Loc: loc}
	if f := s.factory(); f != nil {
		ts, err := f.Tasks.List(ctx, factory.Filter{ProjectID: projectID, Owner: user, Limit: 1 << 20})
		if err != nil {
			return insights.RunReport{}, err
		}
		in.Tasks = ts
	}
	if s.opt.Workflows != nil {
		runs, err := s.opt.Workflows.ListRuns(ctx, workflows.RunFilter{ProjectID: projectID, Limit: maxRunsForInsights})
		if err != nil {
			return insights.RunReport{}, err
		}
		for _, r := range runs {
			if user == "" || r.Owner == user {
				in.Runs = append(in.Runs, r)
			}
		}
	}
	rep := insights.ComputeRuns(in)
	rep.ProjectID = projectID
	rep.GeneratedAt = s.insightsNow()
	return rep, nil
}

func (s *server) projectRunInsights(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleViewer)
	if !ok {
		return
	}
	from, to, loc, ok := s.insightsParams(w, r)
	if !ok {
		return
	}
	rep, err := s.computeRunInsights(r.Context(), p.ID, "", from, to, loc)
	if err != nil {
		fail(w, err)
		return
	}
	s.writeRunInsights(w, r, p.Name, slug(p.Name), rep, loc)
}

func (s *server) myRunInsights(w http.ResponseWriter, r *http.Request, c Caller) {
	from, to, loc, ok := s.insightsParams(w, r)
	if !ok {
		return
	}
	rep, err := s.computeRunInsights(r.Context(), "", c.Actor, from, to, loc)
	if err != nil {
		fail(w, err)
		return
	}
	s.writeRunInsights(w, r, "My runs", "me", rep, loc)
}

func (s *server) writeRunInsights(w http.ResponseWriter, r *http.Request, title, fileSlug string, rep insights.RunReport, loc *time.Location) {
	name := "run-insights-" + fileSlug + "-" + rep.From.In(loc).Format("2006-01-02") + "-to-" + rep.To.Add(-time.Second).In(loc).Format("2006-01-02")
	switch f := r.URL.Query().Get("format"); f {
	case "", "json":
		writeJSONDownload(w, r, name+".json", rep)
	case "html":
		body, err := RenderRunInsightsHTML(title, rep, loc)
		if err != nil {
			fail(w, err)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "private, no-store")
		// The page is static: nothing may run in it or be fetched by it, even if a bug let markup through.
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox")
		if r.URL.Query().Get("download") != "" {
			h.Set("Content-Disposition", `attachment; filename="`+name+`.html"`)
		}
		_, _ = w.Write(body)
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", "format must be json or html.")
	}
}

type runBar struct {
	X, W, YS, HS, YF, HF, YC, HC float64
	Title                        string
}

// RenderRunInsightsHTML renders the standalone report. User text (names of projects, workflows and roles) goes
// through html/template; the chart is SVG computed here.
func RenderRunInsightsHTML(title string, rep insights.RunReport, loc *time.Location) ([]byte, error) {
	const W, H, top, bottom = 720.0, 160.0, 8.0, 20.0
	peak := 1
	for _, d := range rep.Days {
		peak = max(peak, d.Finished)
	}
	var bars []runBar
	if n := len(rep.Days); n > 0 {
		bw := W / float64(n)
		scale := (H - top - bottom) / float64(peak)
		for i, d := range rep.Days {
			b := runBar{X: float64(i)*bw + bw*0.15, W: bw * 0.7,
				Title: fmt.Sprintf("%s: %d finished, %d succeeded, %d failed, %d cancelled", d.Day, d.Finished, d.Succeeded, d.Failed, d.Cancelled)}
			y := H - bottom
			b.HS = float64(d.Succeeded) * scale
			b.YS = y - b.HS
			b.HF = float64(d.Failed) * scale
			b.YF = b.YS - b.HF
			b.HC = float64(d.Cancelled) * scale
			b.YC = b.YF - b.HC
			bars = append(bars, b)
		}
	}
	data := map[string]any{
		"Title": title, "R": rep, "Bars": bars, "W": W, "H": H, "Base": H - bottom, "Peak": peak,
		"Range":     rep.From.In(loc).Format("2 Jan 2006") + " to " + rep.To.Add(-time.Second).In(loc).Format("2 Jan 2006"),
		"Generated": rep.GeneratedAt.In(loc).Format("2 Jan 2006 15:04 MST"),
		"Success":   insights.Percent(rep.SuccessRate), "Failure": insights.Percent(rep.FailureRate),
		"Median": insights.Duration(rep.DurationMedianSec), "P90": insights.Duration(rep.DurationP90Sec),
		"PerDay": fmt.Sprintf("%.1f", rep.RunsPerDay),
		"First":  firstDay(rep.Days, true), "Last": firstDay(rep.Days, false),
	}
	var buf bytes.Buffer
	if err := runReportTmpl.Execute(&buf, data); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func firstDay(days []insights.RunDay, first bool) string {
	if len(days) == 0 {
		return ""
	}
	if first {
		return days[0].Day
	}
	return days[len(days)-1].Day
}

var runReportTmpl = template.Must(template.New("runs").Funcs(template.FuncMap{
	"pct": insights.Percent,
	"f1":  func(v float64) string { return fmt.Sprintf("%.1f", v) },
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Run insights · {{.Title}}</title>
<style>
:root{--bg:#fff;--fg:#1f2328;--muted:#656d76;--border:#d0d7de;--ok:#1a7f37;--bad:#cf222e;--cancel:#8c959f;--card:#f6f8fa}
@media (prefers-color-scheme:dark){:root{--bg:#0d1117;--fg:#e6edf3;--muted:#8d96a0;--border:#30363d;--ok:#3fb950;--bad:#f85149;--cancel:#6e7681;--card:#161b22}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--fg);font:14px/1.5 system-ui,-apple-system,"Segoe UI",sans-serif}
main{max-width:860px;margin:0 auto;padding:24px 16px}h1{font-size:22px;margin:0}h2{font-size:15px;margin:24px 0 8px}
.muted{color:var(--muted)}.tiles{display:grid;grid-template-columns:repeat(auto-fit,minmax(150px,1fr));gap:10px;margin-top:16px}
.tile{border:1px solid var(--border);border-radius:8px;padding:10px;background:var(--card)}.tile b{display:block;font-size:20px;font-variant-numeric:tabular-nums}
table{width:100%;border-collapse:collapse}th,td{text-align:left;padding:6px 8px;border-top:1px solid var(--border)}th{color:var(--muted);font-weight:normal}
td.n,th.n{text-align:right;font-variant-numeric:tabular-nums}svg{width:100%;height:auto}.ok{fill:var(--ok)}.bad{fill:var(--bad)}.cancel{fill:var(--cancel)}
.axis{stroke:var(--border)}.lbl{fill:var(--muted);font-size:10px}.key span{display:inline-block;width:10px;height:10px;border-radius:2px;margin:0 4px 0 12px}
</style></head><body><main>
<h1>Run insights · {{.Title}}</h1>
<p class="muted">{{.Range}} ({{.R.TZ}}) · generated {{.Generated}}</p>
<div class="tiles">
<div class="tile">Success rate<b>{{.Success}}</b><span class="muted">{{.R.Succeeded}} of {{.R.Finished}} finished</span></div>
<div class="tile">Failure rate<b>{{.Failure}}</b><span class="muted">{{.R.Failed}} failed, {{.R.Cancelled}} cancelled</span></div>
<div class="tile">Median duration<b>{{.Median}}</b><span class="muted">p90 {{.P90}}</span></div>
<div class="tile">Runs per day<b>{{.PerDay}}</b><span class="muted">{{.R.InProgress}} in progress</span></div>
</div>
<h2>Finished runs per day</h2>
<p class="key muted"><span class="ok" style="background:var(--ok)"></span>succeeded<span style="background:var(--bad)"></span>failed<span style="background:var(--cancel)"></span>cancelled · peak {{.Peak}}</p>
<svg viewBox="0 0 {{.W}} {{.H}}" role="img" aria-label="Finished runs per day">
<line class="axis" x1="0" x2="{{.W}}" y1="{{.Base}}" y2="{{.Base}}"/>
{{range .Bars}}<g><title>{{.Title}}</title><rect class="ok" x="{{.X}}" y="{{.YS}}" width="{{.W}}" height="{{.HS}}"/><rect class="bad" x="{{.X}}" y="{{.YF}}" width="{{.W}}" height="{{.HF}}"/><rect class="cancel" x="{{.X}}" y="{{.YC}}" width="{{.W}}" height="{{.HC}}"/></g>
{{end}}<text class="lbl" x="0" y="{{.H}}" dy="-4">{{.First}}</text><text class="lbl" x="{{.W}}" y="{{.H}}" dy="-4" text-anchor="end">{{.Last}}</text>
</svg>
<h2>Workflows that fail most</h2>
{{if .R.FailingWorkflows}}<table><thead><tr><th>Workflow</th><th class="n">Finished</th><th class="n">Failed</th><th class="n">Failure rate</th></tr></thead><tbody>
{{range .R.FailingWorkflows}}<tr><td>{{.Name}}</td><td class="n">{{.Runs}}</td><td class="n">{{.Failed}}</td><td class="n">{{pct .FailureRate}}</td></tr>
{{end}}</tbody></table>{{else}}<p class="muted">No workflow run failed.</p>{{end}}
<h2>Roles that fail most</h2>
{{if .R.FailingRoles}}<table><thead><tr><th>Role</th><th class="n">Finished</th><th class="n">Failed</th><th class="n">Failure rate</th></tr></thead><tbody>
{{range .R.FailingRoles}}<tr><td>{{.Name}}</td><td class="n">{{.Runs}}</td><td class="n">{{.Failed}}</td><td class="n">{{pct .FailureRate}}</td></tr>
{{end}}</tbody></table>{{else}}<p class="muted">No factory task failed.</p>{{end}}
<h2>Days</h2>
<table><thead><tr><th>Day</th><th class="n">Finished</th><th class="n">Succeeded</th><th class="n">Failed</th><th class="n">Cancelled</th></tr></thead><tbody>
{{range .R.Days}}<tr><td>{{.Day}}</td><td class="n">{{.Finished}}</td><td class="n">{{.Succeeded}}</td><td class="n">{{.Failed}}</td><td class="n">{{.Cancelled}}</td></tr>
{{end}}</tbody></table>
<p class="muted">A run is a factory task or a workflow run, counted on the day it finished. Success and failure rates are shares of the finished runs; a cancelled run is neither. Duration runs from creation to finish.</p>
</main></body></html>
`))
