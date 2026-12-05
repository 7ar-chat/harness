package product

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/7ar-chat/harness/adapters/store/teamstore"
	"github.com/7ar-chat/harness/adapters/store/workflowstore"
	"github.com/7ar-chat/harness/ai/llm/llmtest"
	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/workflows"
	wfengine "github.com/7ar-chat/harness/features/workflows"
)

// newTerminalRig is newWfRig on the local sandbox backend (a real shell): alice owns the project, bob is a member,
// vic a viewer, carol is outside.
func newTerminalRig(t *testing.T) *wfRig {
	t.Helper()
	tm := teamstore.NewMem()
	for _, l := range []string{"alice", "bob", "vic", "carol"} {
		if _, err := tm.UpsertUser(context.Background(), store.User{Login: l, Name: l, Email: l + "@x.io"}); err != nil {
			t.Fatal(err)
		}
	}
	wr := &wfRig{store: workflowstore.NewMem(nil), tasks: &wfTasks{tasks: map[string]*factory.Task{}}}
	wr.eng = wfengine.New(wfengine.Options{Store: wr.store, Tasks: wr.tasks})
	prod := Options{Team: tm, Workflows: wr.store, WorkflowEngine: wr.eng}
	wr.rig = newRig(t, rigOpts{team: true, local: true, model: llmtest.New(llmtest.Turn{Chunks: llmtest.Text("ok")}), prod: prod})
	wr.project = wr.json("POST", "/api/projects", "alice", `{"name":"api"}`, 201)["id"].(string)
	wr.json("PUT", "/api/projects/"+wr.project+"/members/bob", "alice", `{"role":"member"}`, 204)
	wr.json("PUT", "/api/projects/"+wr.project+"/members/vic", "alice", `{"role":"viewer"}`, 204)
	return wr
}

// dial opens a terminal socket at path as user; a refused upgrade returns its HTTP status.
func (r *rig) dial(path, user string) (*websocket.Conn, int) {
	r.t.Helper()
	h := http.Header{}
	h.Set("X-User", user)
	conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(r.srv.URL, "http")+path, h)
	if err != nil {
		if resp == nil {
			r.t.Fatal(err)
		}
		return nil, resp.StatusCode
	}
	r.t.Cleanup(func() { conn.Close() })
	return conn, 101
}

// shell types line into an open terminal and waits until the screen shows want.
func shell(t *testing.T, conn *websocket.Conn, line, want string) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"type": "input", "data": line + "\r"})
	if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
		t.Fatal(err)
	}
	var screen strings.Builder
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for !strings.Contains(screen.String(), want) {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read: %v; screen:\n%s", err, screen.String())
		}
		if kind == websocket.BinaryMessage {
			screen.Write(data)
		} else if strings.Contains(string(data), `"error"`) {
			t.Fatalf("terminal error: %s", data)
		}
	}
}

func TestAWorkflowStepIsTakenOverInATerminalByMembersOnly(t *testing.T) {
	// Arrange
	r := newTerminalRig(t)
	w := r.published("Gated")
	var run workflows.Run
	r.into("POST", "/api/projects/"+r.project+"/workflow-runs", "bob", `{"workflowId":"`+w.ID+`","inputs":{"task":"ship"}}`, 201, &run)
	path := "/api/workflow-runs/" + run.ID + "/nodes/plan/terminal"

	// Act
	conn, status := r.dial(path, "bob")

	// Assert
	if status != 101 {
		t.Fatalf("member: status %d", status)
	}
	shell(t, conn, `echo "[ws=$(basename "$PWD")-$((6*7))]"`, "-42]")
	for user, want := range map[string]int{"vic": 403, "carol": 404} {
		if _, got := r.dial(path, user); got != want {
			t.Errorf("%s: status %d, want %d", user, got, want)
		}
	}
	if _, got := r.dial("/api/workflow-runs/"+run.ID+"/nodes/nope/terminal", "bob"); got != 404 {
		t.Errorf("unknown step: status %d", got)
	}
}

func TestAProjectThreadsTerminalRefusesViewers(t *testing.T) {
	// Arrange
	r := newTerminalRig(t)
	th := r.json("POST", "/api/threads", "alice", `{"projectId":"`+r.project+`"}`, 201)["id"].(string)

	// Act
	_, viewer := r.dial("/api/threads/"+th+"/terminal", "vic")
	_, outsider := r.dial("/api/threads/"+th+"/terminal", "carol")
	conn, member := r.dial("/api/threads/"+th+"/terminal", "bob")

	// Assert
	if viewer != 403 || outsider != 404 || member != 101 {
		t.Fatalf("viewer %d, outsider %d, member %d", viewer, outsider, member)
	}
	shell(t, conn, "echo [$((1+1))]", "[2]")
}
