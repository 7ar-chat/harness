package conformance

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/7ar-chat/harness/core/store"
)

// ---- pending question ----

func harnessQuestion(t *testing.T, f Factory) {
	ctx := context.Background()
	question := func(runID string) *store.PendingQuestion {
		return &store.PendingQuestion{InterruptID: "int-1", RunID: runID, ToolCallID: "call_ask", Question: "Which one?",
			Options: []store.QuestionOption{{Label: "A", Description: "first"}, {Label: "B"}}, AllowFreeText: true}
	}
	t.Run("OpensAndClearsOnTheThread", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")

		// Act
		setErr := s.SetPendingQuestion(ctx, th.ID, question(""))
		open, _ := s.GetThread(ctx, "alice", th.ID)
		clearErr := s.SetPendingQuestion(ctx, th.ID, nil)
		closed, _ := s.GetThread(ctx, "alice", th.ID)

		// Assert
		q := open.PendingQuestion
		if setErr != nil || q == nil || q.InterruptID != "int-1" || q.ToolCallID != "call_ask" || q.Question != "Which one?" || !q.AllowFreeText ||
			len(q.Options) != 2 || q.Options[0] != (store.QuestionOption{Label: "A", Description: "first"}) || q.Options[1].Label != "B" {
			t.Errorf("open question = %+v, %v", q, setErr)
		}
		if clearErr != nil || closed.PendingQuestion != nil {
			t.Errorf("a nil question must close it: %+v, %v", closed.PendingQuestion, clearErr)
		}
	})
	t.Run("ResumeAnswersTheToolCallWithoutAUserMessage", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		_ = s.SetPendingQuestion(ctx, th.ID, question(""))
		in := harnessNewRun(th.ID, "")
		in.Message = store.Message{}
		in.Resume = &store.Resume{InterruptID: "int-1", Content: "The user chose: A"}

		// Act
		run, msg, err := s.CreateRun(ctx, in)

		// Assert
		if err != nil || msg != nil {
			t.Fatalf("err %v message %+v", err, msg)
		}
		msgs, _ := s.ListMessages(ctx, th.ID)
		if len(msgs) != 1 || msgs[0].Role != store.RoleTool || msgs[0].ToolCallID != "call_ask" || msgs[0].Content != "The user chose: A" || msgs[0].RunID != run.ID {
			t.Errorf("messages = %+v", msgs)
		}
		after, _ := s.GetThread(ctx, "alice", th.ID)
		if after.PendingQuestion != nil {
			t.Errorf("the question stays open after its answer: %+v", after.PendingQuestion)
		}
	})
	t.Run("ResumeOfAnotherInterruptIsRefusedAndChangesNothing", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		_ = s.SetPendingQuestion(ctx, th.ID, question(""))
		in := harnessNewRun(th.ID, "")
		in.Message = store.Message{}
		in.Resume = &store.Resume{InterruptID: "other", Content: "x"}

		// Act
		_, _, err := s.CreateRun(ctx, in)

		// Assert
		after, _ := s.GetThread(ctx, "alice", th.ID)
		msgs, _ := s.ListMessages(ctx, th.ID)
		if !errors.Is(err, store.ErrNoPendingQuestion) {
			t.Errorf("err = %v, want ErrNoPendingQuestion", err)
		}
		if after.PendingQuestion == nil || after.ActiveRun != nil || len(msgs) != 0 {
			t.Errorf("a refused resume must leave the thread as it was: question %+v, run %+v, %d messages", after.PendingQuestion, after.ActiveRun, len(msgs))
		}
	})
	t.Run("ResumeWithoutAQuestionIsRefused", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		in := harnessNewRun(th.ID, "")
		in.Message = store.Message{}
		in.Resume = &store.Resume{InterruptID: "int-1", Content: "x"}

		// Act
		_, _, err := s.CreateRun(ctx, in)

		// Assert
		if !errors.Is(err, store.ErrNoPendingQuestion) {
			t.Errorf("err = %v, want ErrNoPendingQuestion", err)
		}
	})
	t.Run("RunWithoutMessageWhileAQuestionIsPendingIsRefused", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		_ = s.SetPendingQuestion(ctx, th.ID, question(""))
		compact := store.NewRun{RunID: uuid.NewString(), ThreadID: th.ID, UserLogin: "alice", Model: "m", Kind: store.KindCompact}

		// Act
		_, _, err := s.CreateRun(ctx, compact)

		// Assert
		after, _ := s.GetThread(ctx, "alice", th.ID)
		if !errors.Is(err, store.ErrQuestionPending) {
			t.Errorf("err = %v, want ErrQuestionPending", err)
		}
		if after.PendingQuestion == nil {
			t.Errorf("the question must stay open")
		}
	})
	t.Run("NewMessageImplicitlyCancelsTheQuestion", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		_ = s.SetPendingQuestion(ctx, th.ID, question(""))

		// Act
		run, msg, err := s.CreateRun(ctx, harnessNewRun(th.ID, "something else"))

		// Assert
		if err != nil || msg == nil {
			t.Fatalf("err %v message %+v", err, msg)
		}
		msgs, _ := s.ListMessages(ctx, th.ID)
		if len(msgs) != 2 || msgs[0].Role != store.RoleTool || msgs[0].ToolCallID != "call_ask" || msgs[0].Content != store.ImplicitCancelResult ||
			msgs[0].RunID != run.ID || msgs[1].ID != msg.ID {
			t.Errorf("messages = %+v", msgs)
		}
		after, _ := s.GetThread(ctx, "alice", th.ID)
		if after.PendingQuestion != nil {
			t.Errorf("the question stays open after a new message")
		}
	})
	t.Run("DecidingAnApprovalLeavesTheOpenQuestionOpen", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		_, a := apprPausedDone(t, s, th.ID)
		_ = s.SetPendingQuestion(ctx, th.ID, question(""))

		// Act
		_, _, err := s.CreateRun(ctx, apprResume(th.ID, a.ID, store.DecisionApprove, store.ApprovalScopeOnce, store.ApprovalResponse{}))

		// Assert
		after, _ := s.GetThread(ctx, "alice", th.ID)
		if err != nil || after.PendingQuestion == nil || after.PendingQuestion.InterruptID != "int-1" {
			t.Errorf("err %v, question %+v", err, after.PendingQuestion)
		}
	})
	t.Run("ResumeKeepsTheRunScopedApprovalsOfThePausedRun", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		_, a := apprPausedDone(t, s, th.ID)
		approved, _, err := s.CreateRun(ctx, apprResume(th.ID, a.ID, store.DecisionApprove, store.ApprovalScopeRun, store.ApprovalResponse{}))
		if err != nil {
			t.Fatal(err)
		}
		_ = s.SetPendingQuestion(ctx, th.ID, question(approved.ID))
		harnessFinish(t, s, approved.ID)
		in := harnessNewRun(th.ID, "")
		in.Message = store.Message{}
		in.Resume = &store.Resume{InterruptID: "int-1", Content: "A"}

		// Act
		answered, _, err := s.CreateRun(ctx, in)

		// Assert
		pausedRun, _ := s.GetRun(ctx, approved.ID)
		got, _ := s.GetRun(ctx, answered.ID)
		if err != nil || len(pausedRun.ApprovedTools) == 0 || !slices.Equal(got.ApprovedTools, pausedRun.ApprovedTools) {
			t.Errorf("err %v, approved tools of the paused run %q and of the answering run %q", err, pausedRun.ApprovedTools, got.ApprovedTools)
		}
	})
}

// ---- feedback ----

func harnessFeedback(t *testing.T, f Factory) {
	ctx := context.Background()
	t.Run("RatesOwnVisibleAssistantMessages", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		_, a1 := harnessTurn(t, s, th.ID, "q1", "answer 1")
		_, a2 := harnessTurn(t, s, th.ID, "q2", "answer 2")

		// Act
		err1 := s.SetFeedback(ctx, "alice", a1.ID, store.Feedback{Sentiment: "dislike", Comment: "wrong"})
		err2 := s.SetFeedback(ctx, "alice", a2.ID, store.Feedback{Sentiment: "like"})
		err3 := s.SetFeedback(ctx, "alice", a1.ID, store.Feedback{Sentiment: "like", Comment: "better now"})

		// Assert
		if err1 != nil || err2 != nil || err3 != nil {
			t.Fatalf("errors: %v %v %v", err1, err2, err3)
		}
		got, err := s.ListFeedback(ctx, th.ID)
		if err != nil || len(got) != 2 || got[a1.ID] != (store.Feedback{Sentiment: "like", Comment: "better now"}) || got[a2.ID] != (store.Feedback{Sentiment: "like"}) {
			t.Errorf("feedback = %+v, %v", got, err)
		}
	})
	t.Run("DeleteRemovesOnlyThatRating", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		_, a1 := harnessTurn(t, s, th.ID, "q1", "answer 1")
		_, a2 := harnessTurn(t, s, th.ID, "q2", "answer 2")
		_ = s.SetFeedback(ctx, "alice", a1.ID, store.Feedback{Sentiment: "like"})
		_ = s.SetFeedback(ctx, "alice", a2.ID, store.Feedback{Sentiment: "dislike"})

		// Act
		err := s.DeleteFeedback(ctx, "alice", a1.ID)

		// Assert
		got, _ := s.ListFeedback(ctx, th.ID)
		if err != nil || len(got) != 1 || got[a2.ID].Sentiment != "dislike" {
			t.Errorf("DeleteFeedback %v, remaining %+v", err, got)
		}
	})
	t.Run("OtherMessagesUsersAndSentimentsAreRefused", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		user, a1 := harnessTurn(t, s, th.ID, "q1", "answer 1")
		hiddenUser, hidden := harnessTurn(t, s, th.ID, "q2", "answer 2")
		if err := s.(store.HistoryStore).SupersedeFrom(ctx, "alice", th.ID, hiddenUser.ID); err != nil {
			t.Fatal(err)
		}
		gone := harnessThread(t, s, "alice", "gone")
		_, goneAnswer := harnessTurn(t, s, gone.ID, "q", "a")
		if _, err := s.DeleteThread(ctx, "alice", gone.ID); err != nil {
			t.Fatal(err)
		}
		like := store.Feedback{Sentiment: "like"}

		// Act
		set := map[string]error{
			"user message":      s.SetFeedback(ctx, "alice", user.ID, like),
			"other user":        s.SetFeedback(ctx, "bob", a1.ID, like),
			"unknown message":   s.SetFeedback(ctx, "alice", uuid.NewString(), like),
			"superseded":        s.SetFeedback(ctx, "alice", hidden.ID, like),
			"deleted thread":    s.SetFeedback(ctx, "alice", goneAnswer.ID, like),
			"delete user msg":   s.DeleteFeedback(ctx, "alice", user.ID),
			"delete other user": s.DeleteFeedback(ctx, "bob", a1.ID),
			"delete unknown":    s.DeleteFeedback(ctx, "alice", uuid.NewString()),
			"delete superseded": s.DeleteFeedback(ctx, "alice", hidden.ID),
		}
		badSentiment := s.SetFeedback(ctx, "alice", a1.ID, store.Feedback{Sentiment: "meh"})

		// Assert
		for name, err := range set {
			if !errors.Is(err, store.ErrNotFound) {
				t.Errorf("%s: %v, want ErrNotFound", name, err)
			}
		}
		if !store.IsDataError(badSentiment) {
			t.Errorf("sentiment meh: %v, want a data error", badSentiment)
		}
		if got, _ := s.ListFeedback(ctx, th.ID); len(got) != 0 {
			t.Errorf("refused ratings were stored: %+v", got)
		}
	})
	t.Run("ThreadWithoutRatingsListsNone", func(t *testing.T) {
		// Arrange
		s := f(t).Store

		// Act
		got, err := s.ListFeedback(ctx, uuid.NewString())

		// Assert
		if err != nil || len(got) != 0 {
			t.Errorf("feedback = %+v, %v", got, err)
		}
	})
}

// ---- compactions ----

func harnessCompaction(t *testing.T, f Factory) {
	ctx := context.Background()
	t.Run("RecordsAfterTheLastVisibleMessageOldestFirst", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "")
		run, user, _ := s.CreateRun(ctx, harnessNewRun(th.ID, "one"))
		answer := &store.Message{ID: uuid.NewString(), ThreadID: th.ID, RunID: run.ID, Role: store.RoleAssistant, Content: "ok"}
		_ = s.AppendMessages(ctx, answer)
		first := s.RecordCompaction(ctx, store.Compaction{ThreadID: th.ID, RunID: run.ID, Trigger: "auto", TokensBefore: 100, TokensAfter: 20})
		harnessFinish(t, s, run.ID)
		_, second, _ := s.CreateRun(ctx, harnessNewRun(th.ID, "two"))

		// Act
		secondErr := s.RecordCompaction(ctx, store.Compaction{ThreadID: th.ID, Trigger: "manual", TokensBefore: 200, TokensAfter: 30})
		got, err := s.ListCompactions(ctx, th.ID)

		// Assert
		if first != nil || secondErr != nil || err != nil || len(got) != 2 {
			t.Fatalf("errors %v %v %v, compactions %+v", first, secondErr, err, got)
		}
		a, b := got[0], got[1]
		if a.ID == "" || a.ThreadID != th.ID || a.RunID != run.ID || a.AfterMessageID != answer.ID || a.Trigger != "auto" || a.TokensBefore != 100 || a.TokensAfter != 20 || a.CreatedAt.IsZero() {
			t.Errorf("first = %+v (user %s)", a, user.ID)
		}
		if b.ID == "" || b.ID == a.ID || b.RunID != "" || b.AfterMessageID != second.ID || b.Trigger != "manual" || b.TokensBefore != 200 || b.TokensAfter != 30 {
			t.Errorf("second = %+v", b)
		}
	})
	t.Run("SkipsHiddenMessagesAndOtherThreads", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		other := harnessThread(t, s, "alice", "other")
		_, a1 := harnessTurn(t, s, th.ID, "one", "answer 1")
		u2, _ := harnessTurn(t, s, th.ID, "two", "answer 2")
		harnessTurn(t, s, other.ID, "elsewhere", "later in time")
		if err := s.(store.HistoryStore).SupersedeFrom(ctx, "alice", th.ID, u2.ID); err != nil {
			t.Fatal(err)
		}

		// Act
		err := s.RecordCompaction(ctx, store.Compaction{ThreadID: th.ID, Trigger: "auto"})

		// Assert
		got, _ := s.ListCompactions(ctx, th.ID)
		elsewhere, _ := s.ListCompactions(ctx, other.ID)
		if err != nil || len(got) != 1 || got[0].AfterMessageID != a1.ID || len(elsewhere) != 0 {
			t.Errorf("err %v, compactions %+v, other thread %+v", err, got, elsewhere)
		}
	})
	t.Run("ThreadWithoutMessagesRecordsNothing", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")

		// Act
		err := s.RecordCompaction(ctx, store.Compaction{ThreadID: th.ID, Trigger: "auto"})
		unknown := s.RecordCompaction(ctx, store.Compaction{ThreadID: "not-a-uuid", Trigger: "auto"})

		// Assert
		got, listErr := s.ListCompactions(ctx, th.ID)
		none, noneErr := s.ListCompactions(ctx, "not-a-uuid")
		if err != nil || unknown != nil || listErr != nil || noneErr != nil || len(got) != 0 || len(none) != 0 {
			t.Errorf("record %v %v, list %+v %v, %+v %v", err, unknown, got, listErr, none, noneErr)
		}
	})
	t.Run("TriggerMustBeAutoOrManual", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		harnessTurn(t, s, th.ID, "q", "a")

		// Act
		err := s.RecordCompaction(ctx, store.Compaction{ThreadID: th.ID, Trigger: "sometimes"})

		// Assert
		got, _ := s.ListCompactions(ctx, th.ID)
		if !store.IsDataError(err) || len(got) != 0 {
			t.Errorf("err %v, compactions %+v", err, got)
		}
	})
	t.Run("AreNoLongerListedOnceTheirMessageIsHidden", func(t *testing.T) {
		// Arrange
		s := f(t).Store
		th := harnessThread(t, s, "alice", "t")
		_, a1 := harnessTurn(t, s, th.ID, "one", "answer 1")
		_ = s.RecordCompaction(ctx, store.Compaction{ThreadID: th.ID, Trigger: "auto"})
		u2, _ := harnessTurn(t, s, th.ID, "two", "answer 2")
		_ = s.RecordCompaction(ctx, store.Compaction{ThreadID: th.ID, Trigger: "manual"})
		before, _ := s.ListCompactions(ctx, th.ID)

		// Act
		err := s.(store.HistoryStore).SupersedeFrom(ctx, "alice", th.ID, u2.ID)

		// Assert
		after, _ := s.ListCompactions(ctx, th.ID)
		if err != nil || len(before) != 2 || len(after) != 1 || after[0].AfterMessageID != a1.ID || after[0].Trigger != "auto" {
			t.Errorf("err %v, before %+v, after %+v", err, before, after)
		}
	})
}
