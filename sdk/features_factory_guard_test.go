package harness

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/7ar-chat/harness/adapters/store/factorystore"
	"github.com/7ar-chat/harness/core/factory"
)

type recordingController struct {
	factory.Controller
	log *[]string
}

func (c recordingController) Create(_ context.Context, t factory.Task) (*factory.Task, bool, error) {
	*c.log = append(*c.log, "create")
	return &t, true, nil
}

// A trigger's task is checked and created under the host's lock of its project (the one every other creation takes).
func TestTriggerGuardChecksAndCreatesUnderTheProjectLock(t *testing.T) {
	var log []string
	g := triggerGuard{
		Controller: recordingController{log: &log},
		store:      factorystore.NewMem(nil),
		allow:      func(context.Context, factory.Task) bool { log = append(log, "allow"); return true },
		lock: func(_ context.Context, project string) (func(), error) {
			log = append(log, "lock:"+project)
			return func() { log = append(log, "unlock") }, nil
		},
	}
	if _, _, err := g.Create(context.Background(), factory.Task{ProjectID: "p1", Title: "x"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(log, ","); got != "lock:p1,allow,create,unlock" {
		t.Fatalf("order = %s", got)
	}

	// A refused task releases the lock too; a lock that cannot be taken creates nothing.
	log = nil
	g.allow = func(context.Context, factory.Task) bool { log = append(log, "allow"); return false }
	if tk, ok, err := g.Create(context.Background(), factory.Task{ProjectID: "p1", Title: "x"}); err != nil || ok || tk != nil || strings.Join(log, ",") != "lock:p1,allow,unlock" {
		t.Fatalf("refused: %v %v %v %v", tk, ok, err, log)
	}
	log = nil
	g.lock = func(context.Context, string) (func(), error) { return nil, errors.New("cancelled") }
	if _, _, err := g.Create(context.Background(), factory.Task{ProjectID: "p1", Title: "x"}); err == nil || len(log) != 0 {
		t.Fatalf("no lock: %v %v", err, log)
	}
}
