package httpapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// dialTerminal opens the terminal of a thread as user; on a refused upgrade it returns the HTTP status.
func (r *rig) dialTerminal(thread, user, query string, hdr ...string) (*websocket.Conn, int) {
	r.t.Helper()
	u := "ws" + strings.TrimPrefix(r.srv.URL, "http") + "/api/threads/" + thread + "/terminal" + query
	h := http.Header{}
	if user != "" {
		h.Set("X-User", user)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		h.Set(hdr[i], hdr[i+1])
	}
	conn, resp, err := websocket.DefaultDialer.Dial(u, h)
	if err != nil {
		if resp == nil {
			r.t.Fatal(err)
		}
		return nil, resp.StatusCode
	}
	r.t.Cleanup(func() { conn.Close() })
	return conn, 101
}

// termReader collects a terminal socket: the screen (binary frames) and the control messages.
type termReader struct {
	screen  strings.Builder
	control []map[string]any
}

// until reads until ok says so, or fails after 10 s.
func (tr *termReader) until(t *testing.T, conn *websocket.Conn, ok func() bool) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for !ok() {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read: %v; screen so far:\n%s\ncontrol %v", err, tr.screen.String(), tr.control)
		}
		if kind == websocket.BinaryMessage {
			tr.screen.Write(data)
			continue
		}
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		tr.control = append(tr.control, m)
	}
}

func (tr *termReader) got(kind string) map[string]any {
	for _, m := range tr.control {
		if m["type"] == kind {
			return m
		}
	}
	return nil
}

func send(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
		t.Fatal(err)
	}
}

func TestTheTerminalRunsAShellInTheThreadsLocalSandbox(t *testing.T) {
	// Arrange
	r := newRig(t, rigOpts{local: true})
	id := r.newThread("alice")
	conn, status := r.dialTerminal(id, "alice", "?cols=90&rows=20")
	if status != 101 {
		t.Fatalf("status %d", status)
	}
	tr := &termReader{}
	tr.until(t, conn, func() bool { return tr.got("ready") != nil })

	// Act
	send(t, conn, map[string]any{"type": "resize", "cols": 120, "rows": 33})
	send(t, conn, map[string]any{"type": "input", "data": "echo \"[sum=$((40+2))] [size=$(stty size)]\"\r"})
	tr.until(t, conn, func() bool { return strings.Contains(tr.screen.String(), "[size=33 120]") })
	_ = conn.WriteMessage(websocket.BinaryMessage, []byte("exit 4\r"))
	tr.until(t, conn, func() bool { return tr.got("exit") != nil })

	// Assert
	if !strings.Contains(tr.screen.String(), "[sum=42]") {
		t.Fatalf("screen:\n%s", tr.screen.String())
	}
	if code := tr.got("exit")["code"]; code != float64(4) {
		t.Fatalf("exit code %v", code)
	}
}

func TestTheTerminalEchoesThroughAnInteractiveSandboxAndStartsInCwd(t *testing.T) {
	// Arrange
	r := newRig(t, rigOpts{})
	r.backend.Terminals = true
	id := r.newThread("alice")
	conn, status := r.dialTerminal(id, "alice", "?cwd=src")
	if status != 101 {
		t.Fatalf("status %d", status)
	}
	tr := &termReader{}
	tr.until(t, conn, func() bool { return tr.got("ready") != nil })

	// Act
	send(t, conn, map[string]any{"type": "input", "data": "hello\n"})
	tr.until(t, conn, func() bool { return strings.Contains(tr.screen.String(), "hello") })
	_ = conn.Close()

	// Assert
	created := r.backend.Created()
	if len(created) != 1 {
		t.Fatalf("%d sandboxes", len(created))
	}
	it := r.backend.Interactive(created[0].ID())
	if op := it.Opened(); len(op) != 1 || op[0].Cwd != "/workspace/src" {
		t.Fatalf("opened %+v", op)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !it.Terminals()[0].Closed() {
		if time.Now().After(deadline) {
			t.Fatal("closing the socket left the terminal open")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestASandboxWithoutAPTYAnswersNotSupported(t *testing.T) {
	// Arrange
	r := newRig(t, rigOpts{}) // the in-memory backend cannot stream a PTY, like OpenSandbox
	id := r.newThread("alice")
	conn, status := r.dialTerminal(id, "alice", "")
	if status != 101 {
		t.Fatalf("status %d", status)
	}
	tr := &termReader{}

	// Act
	tr.until(t, conn, func() bool { return tr.got("error") != nil })

	// Assert
	if tr.got("error")["code"] != "not_supported" {
		t.Fatalf("control %v", tr.control)
	}
}

func TestTheTerminalIsRefusedBeforeTheUpgrade(t *testing.T) {
	r := newRig(t, rigOpts{})
	id := r.newThread("alice")
	cases := []struct {
		name, user, query string
		hdr               []string
		want              int
	}{
		{"someone else's thread", "bob", "", nil, 404},
		{"no user", "", "", nil, 401},
		{"a start directory outside the workspace", "alice", "?cwd=/etc", nil, 400},
		{"a start directory climbing out", "alice", "?cwd=../../etc", nil, 400},
		{"another origin", "alice", "", []string{"Origin", "https://evil.example"}, 403},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, status := r.dialTerminal(id, c.user, c.query, c.hdr...); status != c.want {
				t.Fatalf("status %d, want %d", status, c.want)
			}
		})
	}
	t.Run("not a websocket", func(t *testing.T) {
		if resp := r.do("GET", "/api/threads/"+id+"/terminal", "alice", ""); resp.StatusCode != 400 {
			t.Fatalf("status %d", resp.StatusCode)
		}
	})
}

func TestTheTerminalNeedsASandboxBackend(t *testing.T) {
	r := newRig(t, rigOpts{noSandbox: true})
	id := r.newThread("alice")
	if _, status := r.dialTerminal(id, "alice", ""); status != 501 {
		t.Fatalf("status %d", status)
	}
}
