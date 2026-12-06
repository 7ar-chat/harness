package work_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/7ar-chat/harness/core/factory"
)

const watchTimeout = 10 * time.Second // the rig has the watcher flush every 200 ms and scan every 400 ms

// watching turns the watcher on for alice with the settings, links her Telegram (chat 111) and Slack (U1), and
// links carol's Telegram (chat 222) without turning her watcher on.
func (e *env) watching(settings string) {
	e.t.Helper()
	e.must("alice", "PUT", "/api/supervisor/settings", settings, 200)
	e.linkTelegram("alice", 111)
	e.linkTelegram("carol", 222)
	e.linkSlack("alice", "U1")
}

func (e *env) tgNever(chat int, contains string, d time.Duration) {
	e.t.Helper()
	time.Sleep(d)
	if m, ok := e.tg.has(chat, contains); ok {
		e.t.Fatalf("chat %d got %v", chat, m["text"])
	}
}

func TestWatcherTellsTheOwnerOnTelegramAndSlackAtOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.watching(`{"watch":true,"stuckMinutes":1,"digest":"immediate"}`)

	// bob's session stops for an approval; alice owns the project, carol only reads it and does not watch.
	th := e.waiting("bob", "Deploy the staging build", "git push origin staging")

	tg := e.tgWait(111, "Deploy the staging build")
	text := tg["text"].(string)
	if !strings.Contains(text, "Needs you") || !strings.Contains(text, "api") || !strings.Contains(text, "waits for an approval") {
		t.Fatalf("telegram batch: %s", text)
	}
	sk := e.skWait("Deploy the staging build")
	if !strings.Contains(sk["text"].(string), "*api*") {
		t.Fatalf("slack batch: %v", sk["text"])
	}
	// The assistant is given the same batch, with ids, as a run on its thread.
	e.eventually("the assistant to be told", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		for _, s := range e.said {
			if strings.HasPrefix(s, "[watcher]") && strings.Contains(s, th) {
				return true
			}
		}
		return false
	})
	if _, ok := e.tg.has(222, "Deploy"); ok {
		t.Fatal("carol, who does not watch, was messaged")
	}
	// It is told once: the same wait is not announced again.
	n := len(e.tg.messages(111))
	time.Sleep(time.Second)
	if m := len(e.tg.messages(111)); m != n {
		t.Fatalf("the same wait was announced again: %v", e.tg.texts(111))
	}
}

func TestWatcherQuietHoursHoldTheBatchUntilTheyEnd(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.clk.set(time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC))
	e.watching(`{"watch":true,"stuckMinutes":1,"digest":"immediate","timezone":"UTC","quietFrom":22,"quietTo":7}`)
	e.waiting("bob", "Rotate the signing keys", "echo rotate")

	// Inside the quiet hours (22:00-07:00) nothing is sent, however many ticks pass.
	e.tgNever(111, "Rotate the signing keys", 1*time.Second)
	// When they end it goes.
	e.clk.set(time.Date(2026, 12, 8, 7, 0, 30, 0, time.UTC))
	e.eventuallyIn(watchTimeout, "the held batch", func() bool { _, ok := e.tg.has(111, "Rotate the signing keys"); return ok })
	e.skWait("Rotate the signing keys")
}

func TestWatcherHourlyDigestGoesOnTheHour(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.clk.set(time.Date(2026, 12, 7, 10, 30, 0, 0, time.UTC))
	e.watching(`{"watch":true,"stuckMinutes":1,"digest":"hourly","timezone":"UTC"}`)
	e.waiting("bob", "Migrate the billing tables", "echo migrate")

	e.tgNever(111, "Migrate the billing tables", 1*time.Second)
	e.clk.set(time.Date(2026, 12, 7, 11, 0, 5, 0, time.UTC))
	e.eventuallyIn(watchTimeout, "the hourly digest", func() bool { _, ok := e.tg.has(111, "Migrate the billing tables"); return ok })
}

func TestWatcherDailyDigestGoesAtTheChosenHour(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.clk.set(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	e.watching(`{"watch":true,"stuckMinutes":1,"digest":"daily","digestHour":9,"timezone":"UTC"}`)
	e.waiting("bob", "Prune the old releases", "echo prune")

	e.tgNever(111, "Prune the old releases", 1*time.Second)
	e.clk.set(time.Date(2026, 12, 8, 9, 0, 5, 0, time.UTC))
	e.eventuallyIn(watchTimeout, "the daily digest", func() bool { _, ok := e.tg.has(111, "Prune the old releases"); return ok })
}

func TestWatcherReadsFactoryWorkThatNeedsAPerson(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.watching(`{"watch":true,"stuckMinutes":1,"digest":"immediate"}`)
	id := e.task("bob", "Reindex the search cluster", "Rebuild the indexes.", 201)["id"].(string)
	if _, err := e.factory.Store.UpdateTask(e.ctx, id, factory.Patch{State: ptr(factory.StateBlocked), BlockedReason: ptr("failing the same way 3 times: exit 1")}); err != nil {
		t.Fatal(err)
	}
	// The watcher scans factory work every minute.
	m := e.tgWaitFor(111, `Task "Reindex the search cluster"`, watchTimeout)
	if !strings.Contains(m["text"].(string), "failed the same way") {
		t.Fatalf("batch: %v", m["text"])
	}
	if _, ok := e.tg.has(222, "Reindex"); ok {
		t.Fatal("carol, who does not watch, was messaged")
	}
}

func (e *env) tgWaitFor(chat int, contains string, d time.Duration) map[string]any {
	e.t.Helper()
	var got map[string]any
	e.eventuallyIn(d, fmt.Sprintf("a Telegram message containing %q (have %v)", contains, e.tg.texts(chat)), func() bool {
		m, ok := e.tg.has(chat, contains)
		got = m
		return ok
	})
	return got
}
