package bench

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

// runExternal runs another coding agent on t, so the same tasks and checks compare agents.
// o.External is a bash command run in the task's repository with the prompt in $BENCH_PROMPT and on stdin;
// its stdout is the final answer. Token counts are not known for an external agent; wall time and pass/fail are.
func runExternal(ctx context.Context, model string, t Task, o Options) Result {
	res := Result{Task: t.Name, Model: model, Status: "not started", Tools: map[string]int{}}
	dir, err := os.MkdirTemp("", "bench-ext-"+t.Name+"-")
	if err != nil {
		res.Status = "setup: " + err.Error()
		return res
	}
	if o.Keep {
		res.Dir = dir
	} else {
		defer os.RemoveAll(dir)
	}
	if err := Materialize(dir, t.Files); err != nil {
		res.Status = "setup: " + err.Error()
		return res
	}
	// A git repository, as real checkouts are (several agents refuse to run outside one).
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=b", "-c", "user.email=b@b", "commit", "-qm", "base"}} {
		c := exec.Command("git", args...)
		c.Dir = dir
		_ = c.Run()
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(rctx, "bash", "-c", o.External)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "BENCH_PROMPT="+t.Prompt)
	cmd.Stdin = strings.NewReader(t.Prompt)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	runErr := cmd.Run()
	res.WallSeconds = time.Since(start).Seconds()
	res.FinalAnswer = tail(strings.TrimSpace(out.String()), 600)
	switch {
	case rctx.Err() != nil:
		res.Status = "timeout"
	case runErr != nil:
		res.Status = "agent exit: " + runErr.Error()
		res.Detail = tail(errb.String(), 400)
	default:
		res.Status = "finished"
	}
	// A crashed or timed-out agent may still have solved it; the repository decides, as for the harness.
	res.Passed, res.VerifyOutput = Check(ctx, t, dir, out.String())
	return res
}
