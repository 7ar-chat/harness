package product

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/7ar-chat/harness/ai"
	"github.com/7ar-chat/harness/ai/llm"
	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/requirements"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
	"github.com/7ar-chat/harness/features/memory"
	"github.com/7ar-chat/harness/hosts/client"
)

// The check before creating work: is someone already on it, was it done, did the team decide against it?
//
// Candidates are every item of the draft's project (open and closed) and the project memory's decisions and
// constraints. Text similarity is lexical and conservative: words are lowercased, stop words dropped, lightly
// stemmed, and weighted by their rarity in the project (IDF) with the generic verbs of work ("fix", "add", "bug")
// counting little, so "Fix login bug" and "Fix signup bug" do not match. The score is
//
//	0.65 × weighted Dice of the titles + 0.35 × TF-IDF cosine of title and spec
//
// and, when the server has an embedder (the memory feature's), half of it is replaced by the embeddings' similarity
// of the best lexical candidates (one call, bounded). A score of at least checkBlock makes an open item "in_progress"
// and a done item (or a merged pull request) "done"; between checkRelated and checkBlock an item is only "similar".
// A draft with fewer than two meaningful words never blocks. A decision or constraint of the project memory that
// shares enough of the draft's words (checkDecision, or the search's semantic score) is put to the model, once, in a
// short bounded prompt: only a "yes, this decision rules it out" makes it "decided_against"; without a model it stays
// "similar". The verdict follows the strongest relation; a blocking verdict needs the token to be passed back.

const (
	checkBlock    = 0.6
	checkRelated  = 0.3
	checkDecision = 0.35
	// checkMaxRelated bounds the list returned.
	checkMaxRelated = 8
	// checkEmbedTop is how many lexical candidates are re-scored with embeddings.
	checkEmbedTop = 12
	checkTimeout  = 8 * time.Second
	judgeTimeout  = 10 * time.Second
)

// WorkJudge asks a model one short question and returns its answer (see Options.WorkJudge).
type WorkJudge func(ctx context.Context, system, prompt string) (string, error)

// ModelJudge is a WorkJudge over the harness's chat models: model "" (or a factory that has none) means no judge.
func ModelJudge(models llm.Factory, model string) WorkJudge {
	if models == nil || model == "" {
		return nil
	}
	return func(ctx context.Context, system, prompt string) (string, error) {
		m, err := models.Model(ctx, model)
		if err != nil {
			return "", err
		}
		out, err := m.Generate(ctx, []*ai.Message{ai.SystemMessage(system), ai.UserMessage(prompt)})
		if err != nil {
			return "", err
		}
		return out.Content, nil
	}
}

// ---- words ----

var checkStop = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`the and for are was were with that this from have has had not but you your our can could would should
		what when where which who why how does did doing done into about than then them they their there here also just only some any all
		its it's out over under more most such very will shall may might must been being onto per via upon each other these those
		les des une est sont avec pour dans que qui pas par sur aux comment pourquoi quoi quel quelle faire fait peut`) {
		m[w] = true
	}
	return m
}()

// checkGeneric are the words of almost every piece of work (stemmed like the text): they count for little.
var checkGeneric = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`fix add bug issue update implement support make change improve error feature task new remove use set get
		create handle allow need want work refactor clean test write run check ensure investigate look please requirement page app code file`) {
		m[checkStem(w)] = true
	}
	return m
}()

// checkStem is a light stemmer: "releases", "released", "releasing" all become "releas".
func checkStem(w string) string {
	for _, suf := range []string{"ations", "ation", "ings", "ing", "ies", "ied", "es", "ed", "ly", "s", "e"} {
		if len(w) > len(suf)+2 && strings.HasSuffix(w, suf) {
			w = strings.TrimSuffix(w, suf)
			if suf == "ies" || suf == "ied" {
				w += "y"
			}
			break
		}
	}
	return w
}

// checkTerms are the meaningful words of a text, stemmed, in order.
func checkTerms(text string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		isNum := strings.IndexFunc(f, func(r rune) bool { return !unicode.IsDigit(r) }) < 0
		switch {
		case isNum && len(f) < 2:
			continue
		case !isNum && (len([]rune(f)) < 3 || checkStop[f]):
			continue
		}
		out = append(out, checkStem(f))
	}
	return out
}

// textIndex holds the document frequencies of a project's items, for the weights.
type textIndex struct {
	df map[string]int
	n  int
}

func newTextIndex(docs [][]string) *textIndex {
	ix := &textIndex{df: map[string]int{}, n: len(docs)}
	for _, d := range docs {
		seen := map[string]bool{}
		for _, t := range d {
			if !seen[t] {
				seen[t] = true
				ix.df[t]++
			}
		}
	}
	return ix
}

// weight is a term's IDF (smoothed), small for the generic words of work.
func (ix *textIndex) weight(t string) float64 {
	w := math.Log(float64(ix.n+2)/float64(ix.df[t]+1)) + 1
	if checkGeneric[t] {
		w *= 0.25
	}
	return w
}

func termSet(ts []string) map[string]bool {
	m := make(map[string]bool, len(ts))
	for _, t := range ts {
		m[t] = true
	}
	return m
}

// dice is the weighted Dice coefficient of two term sets.
func (ix *textIndex) dice(a, b map[string]bool) float64 {
	var common, wa, wb float64
	for t := range a {
		w := ix.weight(t)
		wa += w
		if b[t] {
			common += w
		}
	}
	for t := range b {
		wb += ix.weight(t)
	}
	if wa+wb == 0 {
		return 0
	}
	return 2 * common / (wa + wb)
}

// coverage is the weighted share of a's terms that b has.
func (ix *textIndex) coverage(a, b map[string]bool) float64 {
	var have, all float64
	for t := range a {
		w := ix.weight(t)
		all += w
		if b[t] {
			have += w
		}
	}
	if all == 0 {
		return 0
	}
	return have / all
}

// cosine is the TF-IDF cosine of two term lists.
func (ix *textIndex) cosine(a, b []string) float64 {
	va, vb := map[string]float64{}, map[string]float64{}
	for _, t := range a {
		va[t] += ix.weight(t)
	}
	for _, t := range b {
		vb[t] += ix.weight(t)
	}
	var dot, na, nb float64
	for t, x := range va {
		na += x * x
		dot += x * vb[t]
	}
	for _, y := range vb {
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

// draftText is what a draft is compared by.
type draftText struct {
	title, all []string
}

func newDraftText(title, body string) draftText {
	dt := draftText{title: checkTerms(title), all: checkTerms(title + "\n" + body)}
	if len(dt.title) == 0 { // a session started from its first message has no title: its first line stands for one
		first, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
		dt.title = checkTerms(first)
		if len(dt.title) > 20 {
			dt.title = dt.title[:20]
		}
	}
	return dt
}

// lexical scores a candidate against a draft.
func (ix *textIndex) lexical(d draftText, title, all []string) float64 {
	ts := ix.dice(termSet(d.title), termSet(title))
	// A short draft title fully inside a longer candidate title still says "the same thing".
	if cov := ix.coverage(termSet(d.title), termSet(title)); len(d.title) >= 2 && cov > ts {
		ts = math.Max(ts, 0.9*cov*ix.coverage(termSet(title), termSet(d.all)))
	}
	return 0.65*ts + 0.35*ix.cosine(d.all, all)
}

// embedSim maps an embeddings cosine to 0..1 for the check: unrelated texts sit low, paraphrases high.
func embedSim(c float64) float64 { return math.Max(0, math.Min(1, (c-0.3)/0.5)) }

// queryMatcher filters listed items by a query (Filter.Query).
type queryMatcher struct {
	ok []bool
}

func (q *queryMatcher) match(i int) bool { return i < len(q.ok) && q.ok[i] }

// newQueryMatcher marks the entries a query matches: most of its words are in the title, summary or spec, or (with an
// embedder) its meaning is close.
func (s *server) newQueryMatcher(ctx context.Context, query string, entries []workEntry) *queryMatcher {
	docs := make([][]string, len(entries))
	for i, e := range entries {
		docs[i] = checkTerms(e.item.Title + "\n" + e.item.Summary + "\n" + e.spec)
	}
	ix := newTextIndex(docs)
	qt := termSet(checkTerms(query))
	m := &queryMatcher{ok: make([]bool, len(entries))}
	for i := range entries {
		m.ok[i] = len(qt) > 0 && ix.coverage(qt, termSet(docs[i])) >= 0.6
	}
	if emb := s.embedder(); emb != nil && len(entries) > 0 && len(entries) <= workMaxLimit*2 {
		ctx, cancel := context.WithTimeout(ctx, checkTimeout)
		defer cancel()
		texts := []string{query}
		for _, e := range entries {
			texts = append(texts, clip(e.item.Title+"\n"+e.spec, 1000))
		}
		if vs, err := emb.Embed(ctx, texts); err == nil && len(vs) == len(texts) {
			for i := range entries {
				if embedSim(memory.CosineVec(vs[0], vs[i+1])) >= 0.75 {
					m.ok[i] = true
				}
			}
		}
	}
	return m
}

// embedder is the memory feature's embedder (nil when the server has none).
func (s *server) embedder() memory.Embedder {
	if s.H.Memory == nil {
		return nil
	}
	return s.H.Memory.Options().Embedder
}

// ---- the token ----

var (
	workKeyOnce sync.Once
	workKeyRand []byte
)

// workKey signs acknowledgement tokens: the server's secret key, else a key of this process.
func (s *server) workKey() []byte {
	if len(s.opt.SecretKey) > 0 {
		return s.opt.SecretKey
	}
	workKeyOnce.Do(func() {
		workKeyRand = make([]byte, 32)
		_, _ = rand.Read(workKeyRand)
	})
	return workKeyRand
}

// normDraft is the draft's text as the token binds it: lowercased, spaces collapsed.
func normDraft(d work.Draft) string {
	return strings.Join(strings.Fields(strings.ToLower(d.Title+"\n"+d.Body)), " ")
}

// checkToken acknowledges exactly one draft (project and text) with one verdict.
func (s *server) checkToken(d work.Draft, v work.Verdict) string {
	mac := hmac.New(sha256.New, s.workKey())
	mac.Write([]byte("work-check\x00" + d.ProjectID + "\x00" + normDraft(d) + "\x00" + string(v)))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// ---- the check ----

// checkOpts narrow a check.
type checkOpts struct {
	// exclude leaves an item out (the requirement being dispatched, the issue's own requirement, a trigger's earlier
	// ticks).
	exclude func(e *workEntry) bool
}

type scored struct {
	e     *workEntry
	score float64
}

// Check implements work.Service.
func (w *workService) Check(ctx context.Context, actor work.Actor, d work.Draft) (work.CheckResult, error) {
	return w.check(ctx, actor, d, checkOpts{})
}

func (w *workService) check(ctx context.Context, actor work.Actor, d work.Draft, o checkOpts) (work.CheckResult, error) {
	s := w.s
	if d.ProjectID == "" {
		return work.CheckResult{}, fmt.Errorf("%w: a draft names its project", work.ErrInvalid)
	}
	if strings.TrimSpace(d.Title+d.Body) == "" {
		return work.CheckResult{}, fmt.Errorf("%w: a draft needs a title or a body", work.ErrInvalid)
	}
	role, err := s.workRole(ctx, d.ProjectID, actor.Login)
	if err != nil {
		return work.CheckResult{}, err
	}
	p, err := s.team.GetProject(ctx, d.ProjectID)
	if err != nil {
		return work.CheckResult{}, work.ErrNotFound
	}
	entries, err := s.projectEntries(ctx, store.ProjectRole{Project: *p, Role: role}, scanOpts{closed: true})
	if err != nil {
		return work.CheckResult{}, err
	}
	dt := newDraftText(d.Title, d.Body)
	docs := make([][]string, 0, len(entries)+1)
	titles := make([][]string, len(entries))
	alls := make([][]string, len(entries))
	for i, e := range entries {
		titles[i] = checkTerms(e.item.Title)
		alls[i] = checkTerms(e.item.Title + "\n" + e.spec)
		docs = append(docs, alls[i])
	}
	docs = append(docs, dt.all)
	ix := newTextIndex(docs)
	var cands []scored
	for i := range entries {
		e := &entries[i]
		if o.exclude != nil && o.exclude(e) {
			continue
		}
		if sc := ix.lexical(dt, titles[i], alls[i]); sc > 0.1 {
			cands = append(cands, scored{e, sc})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	s.embedRescore(ctx, d, cands)
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })

	vague := len(termSet(dt.all)) < 2
	names := s.ownerNames(ctx, cands)
	var related []work.Related
	forgeCalls := 0
	for _, c := range cands {
		if c.score < checkRelated || len(related) >= checkMaxRelated {
			break
		}
		it := c.e.item
		rel := work.RelationSimilar
		strong := c.score >= checkBlock && !vague
		switch {
		case strong && it.State.Open():
			rel = work.RelationInProgress
		case strong && it.State == work.StateDone:
			rel = work.RelationDone
		case strong && c.e.task != nil && c.e.task.PR.Number > 0 && forgeCalls < 3:
			// A pull request of a task that failed or was cancelled may still have been merged by a person.
			forgeCalls++
			if s.mergedOnForge(ctx, c.e.task) {
				rel = work.RelationDone
				it.PR = &work.PR{Number: c.e.task.PR.Number, URL: c.e.task.PR.URL, State: "merged"}
			}
		}
		related = append(related, work.Related{Relation: rel, Score: round2(c.score), Why: whyItem(it, rel, names), Item: &it})
	}
	related = append(related, w.decisions(ctx, d, dt, vague)...)
	sort.SliceStable(related, func(i, j int) bool {
		a, b := relationRank(related[i].Relation), relationRank(related[j].Relation)
		if a != b {
			return a < b
		}
		return related[i].Score > related[j].Score
	})
	if len(related) > checkMaxRelated {
		related = related[:checkMaxRelated]
	}
	res := work.CheckResult{Verdict: work.VerdictClear, Related: related}
	if res.Related == nil {
		res.Related = []work.Related{}
	}
	if len(related) > 0 {
		switch related[0].Relation {
		case work.RelationInProgress:
			res.Verdict = work.VerdictDuplicate
		case work.RelationDecidedAgainst:
			res.Verdict = work.VerdictDecidedAgainst
		case work.RelationDone:
			res.Verdict = work.VerdictAlreadyDone
		default:
			res.Verdict = work.VerdictRelated
		}
	}
	if res.Blocking() {
		res.Token = s.checkToken(d, res.Verdict)
	}
	return res, nil
}

// relationRank orders the relations, strongest first.
func relationRank(r work.Relation) int {
	switch r {
	case work.RelationInProgress:
		return 0
	case work.RelationDecidedAgainst:
		return 1
	case work.RelationDone:
		return 2
	}
	return 3
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }

// embedRescore replaces half of the lexical score of the best candidates by the embeddings' similarity (one call).
func (s *server) embedRescore(ctx context.Context, d work.Draft, cands []scored) {
	emb := s.embedder()
	if emb == nil || len(cands) == 0 {
		return
	}
	n := min(len(cands), checkEmbedTop)
	texts := []string{clip(d.Title+"\n"+d.Body, 2000)}
	for _, c := range cands[:n] {
		texts = append(texts, clip(c.e.item.Title+"\n"+c.e.spec, 2000))
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	vs, err := emb.Embed(ctx, texts)
	if err != nil || len(vs) != len(texts) {
		if err != nil {
			slog.Debug("work: embedding the check failed; words only", "error", err)
		}
		return
	}
	for i := range cands[:n] {
		cands[i].score = 0.5*cands[i].score + 0.5*embedSim(memory.CosineVec(vs[0], vs[i+1]))
	}
}

// mergedOnForge asks the code host whether a task's pull request was merged.
func (s *server) mergedOnForge(ctx context.Context, t *factory.Task) bool {
	fg := s.forge()
	if fg == nil || t.Repo == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	pr, err := fg.GetPR(ctx, t.Repo, t.PR.Number)
	return err == nil && pr.State == "merged"
}

// ownerNames are the display names of the candidates' owners.
func (s *server) ownerNames(ctx context.Context, cands []scored) map[string]string {
	var logins []string
	for i, c := range cands {
		if i >= checkMaxRelated*2 {
			break
		}
		if c.e.item.Owner != "" {
			logins = append(logins, c.e.item.Owner)
		}
	}
	out := map[string]string{}
	if len(logins) == 0 {
		return out
	}
	us, err := s.team.GetUsers(ctx, logins)
	if err != nil {
		return out
	}
	for l, u := range us {
		if u != nil && strings.TrimSpace(u.Name) != "" {
			out[l] = strings.Fields(u.Name)[0]
		}
	}
	return out
}

// ---- why lines ----

var kindNoun = map[work.Kind]string{work.KindSession: "session", work.KindTask: "task", work.KindRequirement: "requirement", work.KindRun: "workflow run"}

// whose is "Alice's task" (or "a task" without an owner).
func whose(it work.Item, names map[string]string) string {
	n := kindNoun[it.Kind]
	if it.Owner == "" {
		return "a " + n
	}
	who := it.Owner
	if names[who] != "" {
		who = names[who]
	}
	return who + "'s " + n
}

// span is a duration in a few words: "5 min", "2h", "3 days".
func span(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "a moment"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// ago says when t was: "just now", "2h ago", "yesterday", "last week", "on 3 March".
func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case t.IsZero():
		return "some time ago"
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 48*time.Hour:
		return "yesterday"
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	case d < 14*24*time.Hour:
		return "last week"
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%d weeks ago", int(d.Hours()/24/7))
	}
	return "on " + onDate(t)
}

// onDate is "3 March" (with the year when it is not this one).
func onDate(t time.Time) string {
	if t.Year() != time.Now().Year() {
		return t.Format("2 January 2006")
	}
	return t.Format("2 January")
}

// statePhrase says where an item stands: "running for 2h", "in review (#112)", "failed 2 days ago".
func statePhrase(it work.Item) string {
	switch it.State {
	case work.StateQueued:
		return "queued " + ago(it.CreatedAt)
	case work.StateRunning:
		return "running for " + span(time.Since(it.CreatedAt))
	case work.StateNeedsYou:
		what := "a person"
		if it.Need != nil {
			switch it.Need.Kind {
			case work.NeedApproval:
				what = "an approval"
			case work.NeedAnswer:
				what = "an answer"
			case work.NeedGate:
				what = "a gate decision"
			case work.NeedMerge:
				what = "a merge"
			case work.NeedBudget:
				what = "more budget"
			}
		}
		return "waiting for " + what + " (started " + ago(it.CreatedAt) + ")"
	case work.StateInReview:
		if it.PR != nil {
			return fmt.Sprintf("in review in #%d", it.PR.Number)
		}
		return "in review"
	case work.StateIdle:
		return "idle since " + strings.TrimSuffix(ago(it.UpdatedAt), " ago")
	case work.StateDone:
		return "done " + ago(it.UpdatedAt)
	case work.StateFailed:
		return "failed " + ago(it.UpdatedAt)
	case work.StateCancelled:
		return "cancelled " + ago(it.UpdatedAt)
	}
	return string(it.State)
}

// whyItem is the one line a person reads about a related item.
func whyItem(it work.Item, rel work.Relation, names map[string]string) string {
	if rel == work.RelationDone && it.PR != nil && it.PR.Number > 0 {
		return fmt.Sprintf("merged in #%d %s (%s)", it.PR.Number, ago(it.UpdatedAt), whose(it, names))
	}
	return whose(it, names) + ", " + statePhrase(it)
}

// ---- decisions ----

// memHit is a decision or constraint of the project memory.
type memHit struct {
	id, title, text string
	at              time.Time
	sim             float64
}

// isDecision reports whether a search hit is a decision or a constraint.
func isDecision(h map[string]any) bool {
	path, _ := h["path"].(string)
	if strings.Contains(path, "/decisions/") || strings.Contains(path, "/constraints/") {
		return true
	}
	tags, _ := h["tags"].([]string)
	for _, t := range tags {
		switch strings.ToLower(t) {
		case "decision", "decisions", "constraint", "constraints", "accepted_decision", "architecture_decision":
			return true
		}
	}
	return false
}

// decisions are the project memory's decisions and constraints a draft touches: decided_against when the model says
// one rules the draft out, else similar.
func (w *workService) decisions(ctx context.Context, d work.Draft, dt draftText, vague bool) []work.Related {
	s := w.s
	if s.H.Memory == nil {
		return nil
	}
	res := s.H.Memory.Search(ctx, ProjectMemoryPrefix+d.ProjectID, memory.SearchInput{Query: clip(d.Title+"\n"+d.Body, 1500), TopK: 20})
	if res.IsError {
		return nil
	}
	list, _ := res.Data["results"].([]map[string]any)
	ix := newTextIndex(nil)
	var hits []memHit
	seen := map[string]bool{}
	for _, h := range list {
		id, _ := h["id"].(string)
		if !isDecision(h) || seen[id] {
			continue
		}
		seen[id] = true
		title, _ := h["title"].(string)
		snippet, _ := h["snippet"].(string)
		text := snippet
		if g := s.H.Memory.Get(ctx, ProjectMemoryPrefix+d.ProjectID, id, "", false); !g.IsError {
			if m, ok := g.Data["memory"].(map[string]any); ok {
				if c, ok := m["content"].(string); ok && c != "" {
					text = c
				}
			}
		}
		terms := termSet(checkTerms(title + "\n" + text))
		sim := ix.coverage(termSet(dt.title), terms)
		if cov := ix.coverage(termSet(dt.all), terms); cov > sim {
			sim = 0.5*sim + 0.5*cov
		}
		if comp, ok := h["rank_components"].(map[string]float64); ok && s.embedder() != nil {
			sim = math.Max(sim, comp["semantic"])
		}
		at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(h["timestamp"]))
		hits = append(hits, memHit{id: id, title: title, text: oneLine(text, 600), at: at, sim: sim})
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].sim > hits[j].sim })
	var out []work.Related
	var judged []memHit
	for _, h := range hits {
		if h.sim < checkRelated {
			break
		}
		if h.sim >= checkDecision && len(judged) < 3 && !vague {
			judged = append(judged, h)
		}
	}
	against := map[string]bool{}
	if len(judged) > 0 && s.opt.WorkJudge != nil {
		against = s.judgeDecisions(ctx, d, judged)
	}
	for _, h := range hits {
		if h.sim < checkRelated || len(out) >= 3 {
			break
		}
		rel, why := work.RelationSimilar, "noted "+onDateOr(h.at)+": "+oneLine(h.text, 200)
		if against[h.id] {
			rel, why = work.RelationDecidedAgainst, "decided "+onDateOr(h.at)+": "+oneLine(h.text, 200)
		}
		out = append(out, work.Related{Relation: rel, Score: round2(h.sim), Why: why, Memory: &work.MemoryRef{ID: h.id, Text: h.text}})
	}
	return out
}

func onDateOr(t time.Time) string {
	if t.IsZero() {
		return "earlier"
	}
	return "on " + onDate(t)
}

const judgeSystem = `You check whether a team's recorded decisions rule out a proposed piece of work. ` +
	`A decision rules it out only when doing the work would go against it (the team decided not to do it, chose another way, or forbade it). ` +
	`Being on the same topic is not enough. Answer with JSON only: {"against": [numbers]}, [] when none clearly does.`

var judgeNumbers = regexp.MustCompile(`\{[^{}]*"against"[^{}]*\}`)

// judgeDecisions asks the model, once, which decisions rule the draft out; any failure answers "none".
func (s *server) judgeDecisions(ctx context.Context, d work.Draft, hits []memHit) map[string]bool {
	var b strings.Builder
	b.WriteString("Proposed work:\n" + clip(strings.TrimSpace(d.Title), 200) + "\n")
	if body := strings.TrimSpace(d.Body); body != "" {
		b.WriteString(clip(body, 800) + "\n")
	}
	b.WriteString("\nRecorded decisions:\n")
	for i, h := range hits {
		fmt.Fprintf(&b, "[%d] %s\n", i+1, clip(strings.TrimSpace(h.title+": "+h.text), 500))
	}
	b.WriteString("\nWhich decisions rule this work out?")
	ctx, cancel := context.WithTimeout(ctx, judgeTimeout)
	defer cancel()
	out, err := s.opt.WorkJudge(ctx, judgeSystem, b.String())
	if err != nil {
		slog.Warn("work: judging decisions failed; reported as similar", "error", err)
		return map[string]bool{}
	}
	var ans struct {
		Against []json.Number `json:"against"`
	}
	raw := judgeNumbers.FindString(out)
	if raw == "" || json.Unmarshal([]byte(raw), &ans) != nil {
		return map[string]bool{}
	}
	res := map[string]bool{}
	for _, n := range ans.Against {
		if i, err := strconv.Atoi(n.String()); err == nil && i >= 1 && i <= len(hits) {
			res[hits[i-1].id] = true
		}
	}
	return res
}

// ---- create ----

// Create implements work.Service.
func (w *workService) Create(ctx context.Context, actor work.Actor, d work.Draft) (work.Item, error) {
	return w.create(ctx, actor, d, checkOpts{})
}

// create checks the draft and makes it, unless the check blocks and the draft does not carry its token.
func (w *workService) create(ctx context.Context, actor work.Actor, d work.Draft, o checkOpts) (work.Item, error) {
	s := w.s
	d.Title, d.Body = strings.TrimSpace(d.Title), strings.TrimSpace(d.Body)
	if d.ProjectID == "" {
		return work.Item{}, fmt.Errorf("%w: shared work lives in a project: name it", work.ErrInvalid)
	}
	role, err := s.workRole(ctx, d.ProjectID, actor.Login)
	if err != nil {
		return work.Item{}, err
	}
	if !store.RoleAtLeast(role, store.RoleMember) {
		return work.Item{}, work.ErrForbidden
	}
	p, err := s.team.GetProject(ctx, d.ProjectID)
	if err != nil {
		return work.Item{}, work.ErrNotFound
	}
	if d.Kind == "" {
		d.Kind = work.KindTask
		if s.factory() == nil {
			d.Kind = work.KindSession
		}
	}
	switch d.Kind {
	case work.KindTask:
		if s.factory() == nil {
			return work.Item{}, fmt.Errorf("%w: this server has no agent factory: start a session instead", work.ErrInvalid)
		}
		if d.Title == "" || d.Body == "" {
			return work.Item{}, fmt.Errorf("%w: a task needs a title and a spec", work.ErrInvalid)
		}
		switch d.Policy {
		case "", factory.PolicySandboxed, factory.PolicySupervised:
		default:
			return work.Item{}, fmt.Errorf("%w: a task's policy is sandboxed or supervised", work.ErrInvalid)
		}
	case work.KindSession:
		if d.Body == "" && d.Title == "" {
			return work.Item{}, fmt.Errorf("%w: a session needs a first message", work.ErrInvalid)
		}
	case work.KindRequirement:
		if s.opt.Requirements == nil {
			return work.Item{}, fmt.Errorf("%w: this server does not track requirements", work.ErrInvalid)
		}
		if d.Title == "" {
			return work.Item{}, fmt.Errorf("%w: a requirement needs a title", work.ErrInvalid)
		}
	default:
		return work.Item{}, fmt.Errorf("%w: work of kind %q cannot be created", work.ErrInvalid, d.Kind)
	}
	var parent *requirements.Requirement
	if d.ParentID != "" {
		if s.opt.Requirements == nil || d.Kind == work.KindRequirement {
			return work.Item{}, fmt.Errorf("%w: the parent must be a requirement", work.ErrInvalid)
		}
		parent, err = s.opt.Requirements.Get(ctx, d.ParentID)
		if err != nil || parent.ProjectID != p.ID {
			return work.Item{}, fmt.Errorf("%w: no such requirement in the project", work.ErrInvalid)
		}
	}
	unlock, err := s.lockCreations(ctx, p.ID)
	if err != nil {
		return work.Item{}, err
	}
	defer unlock()
	res, err := w.check(ctx, actor, d, o)
	if err != nil {
		return work.Item{}, err
	}
	if res.Blocking() && !hmac.Equal([]byte(d.Acknowledged), []byte(res.Token)) {
		return work.Item{}, &work.RelatedError{Result: res}
	}
	c := Caller{Login: actor.Login, Actor: actor.Login, ProjectID: p.ID, Role: role}
	detail := map[string]any{"via": string(actor.Channel), "verdict": string(res.Verdict)}
	if res.Blocking() {
		detail["acknowledged"] = true
	}
	var ref work.Ref
	switch d.Kind {
	case work.KindTask:
		f := s.factory()
		t, _, err := f.Tasks.Create(ctx, factory.Task{
			ProjectID: p.ID, Owner: actor.Login, Title: d.Title, Spec: d.Body, Role: d.Role, Policy: d.Policy,
			Repo: projectRepo(p), BaseBranch: p.DefaultBranch, Source: factory.Source{Kind: sourceOfChannel(actor.Channel)},
		})
		if err != nil {
			return work.Item{}, taskErr(err)
		}
		f.Tasks.Kick()
		detail["task"], detail["title"] = t.ID, t.Title
		s.note(c, "", "task.create", detail, FeedEvent{Type: "task.created", Title: t.Title})
		ref = work.Ref{Kind: work.KindTask, ID: t.ID}
		if parent != nil {
			s.linkToRequirement(ctx, parent, requirements.Patch{AddTaskID: t.ID})
		}
	case work.KindSession:
		id, err := s.startSession(ctx, actor, p.ID, d.Title, firstNonEmpty(d.Body, d.Title), d.Role, detail)
		if err != nil {
			return work.Item{}, err
		}
		ref = work.Ref{Kind: work.KindSession, ID: id}
		if parent != nil {
			s.linkToRequirement(ctx, parent, requirements.Patch{AddThreadID: id})
		}
	case work.KindRequirement:
		r, _, err := s.opt.Requirements.Create(ctx, requirements.Requirement{ProjectID: p.ID, Author: actor.Login, Title: d.Title, Body: d.Body,
			Source: requirements.Origin{Kind: requirements.SourceManual}})
		if errors.Is(err, requirements.ErrInvalid) {
			return work.Item{}, fmt.Errorf("%w: %s", work.ErrInvalid, err.Error())
		}
		if err != nil {
			return work.Item{}, err
		}
		detail["requirement"], detail["title"] = r.ID, r.Title
		s.note(c, "", "requirement.create", detail, FeedEvent{Type: "requirement.changed", Title: r.Title})
		ref = work.Ref{Kind: work.KindRequirement, ID: r.ID}
	}
	e, err := w.load(ctx, actor, ref)
	if err != nil {
		return work.Item{}, err
	}
	return e.item, nil
}

// linkToRequirement links new work to a requirement and moves a requirement nobody worked on yet to in progress.
func (s *server) linkToRequirement(ctx context.Context, r *requirements.Requirement, patch requirements.Patch) {
	if r.Status == requirements.StatusBacklog || r.Status == requirements.StatusReady {
		st := requirements.StatusInProgress
		patch.Status = &st
	}
	if _, err := s.opt.Requirements.Update(ctx, r.ID, patch); err != nil {
		slog.Warn("work: linking new work to its requirement failed", "requirement", r.ID, "error", err)
	}
}

// startSession starts a session of a project owned by the actor, whose first message is prompt, and returns its id.
func (s *server) startSession(ctx context.Context, actor work.Actor, projectID, title, prompt, role string, detail map[string]any) (string, error) {
	th, err := s.H.Store.CreateThread(ctx, actor.Login, title)
	if err != nil {
		return "", err
	}
	meta := store.ThreadMeta{ThreadID: th.ID, ProjectID: projectID, Owner: actor.Login, CreatedBy: actor.Login, Kind: store.ThreadChat}
	if err := s.team.SetThreadMeta(ctx, meta); err != nil {
		_, _ = s.H.DeleteThread(ctx, actor.Login, th.ID)
		return "", err
	}
	pc := Caller{Login: actor.Login, Actor: actor.Login, ProjectID: projectID}
	run, err := s.threadClient(actor.Login, actor).Send(ctx, th.ID, prompt, client.SendOptions{Role: role})
	if err != nil {
		return "", err
	}
	s.note(pc, th.ID, "thread.create", detail, FeedEvent{Type: "thread.created", Title: th.Title})
	s.AfterRun(pc, run, "work.create", detail)
	return th.ID, nil
}
