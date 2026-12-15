package scheduledtask

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luoye663/nxpanel/internal/db"
)

type retryTestHandler struct {
	typeName string
	attempts atomic.Int32
	runCtxs  chan RunContext
	errToRet error
}

func (h *retryTestHandler) Type() string { return h.typeName }

func (h *retryTestHandler) Definition() TaskDefinition {
	return TaskDefinition{Type: h.typeName}
}

func (h *retryTestHandler) DefaultParams() json.RawMessage { return json.RawMessage("{}") }

func (h *retryTestHandler) ValidateParams(raw json.RawMessage) (json.RawMessage, error) {
	return raw, nil
}

func (h *retryTestHandler) Run(_ context.Context, _ Task, rc RunContext) error {
	h.attempts.Add(1)
	h.runCtxs <- rc
	return h.errToRet
}

func TestRunnerSchedulesRetryAndTracksAttempt(t *testing.T) {
	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.RunMigrations(database); err != nil {
		t.Fatal(err)
	}
	repo := NewRepo(database)
	registry := NewRegistry()
	handler := &retryTestHandler{
		typeName: "test.retry",
		runCtxs:  make(chan RunContext, 4),
		errToRet: errors.New("boom"),
	}
	registry.Register(handler)
	runner := NewRunner(repo, registry, "runner-retry", 2)

	due := time.Now().UTC().Add(-time.Minute)
	task := &Task{
		ID:                "task_retry_1",
		Name:              "Retry Task",
		Type:              "test.retry",
		Enabled:           true,
		ScheduleKind:      ScheduleInterval,
		ScheduleExpr:      "12h",
		Timezone:          "UTC",
		MissedPolicy:      MissedRunOnce,
		ConcurrencyPolicy: ConcurrencySkip,
		TimeoutSeconds:    60,
		MaxRetries:        1,
		RetryDelaySeconds: 120,
		Status:            TaskStatusIdle,
		NextRunAt:         &due,
		CreatedAt:         due,
		UpdatedAt:         due,
	}
	if err := repo.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}

	// 第 1 次执行失败，应按 RetryDelaySeconds (120s) 安排重试，而非等 12h。
	beforeRun1 := time.Now().UTC()
	runner.Run(context.Background(), task.ID, TriggerSchedule)
	rc1 := <-handler.runCtxs
	if rc1.Attempt != 1 || rc1.Trigger != TriggerSchedule {
		t.Fatalf("first run ctx = %+v, want Attempt=1 Trigger=schedule", rc1)
	}
	after1, err := repo.Get(context.Background(), task.ID)
	if err != nil || after1 == nil || after1.NextRunAt == nil {
		t.Fatalf("after first run task=%+v err=%v", after1, err)
	}
	retryDelay := after1.NextRunAt.Sub(beforeRun1)
	if retryDelay < 100*time.Second || retryDelay > 140*time.Second {
		t.Fatalf("expected ~120s retry delay, got %v", retryDelay)
	}

	// 将重试时间拨回已到期，验证第 2 次抢锁自动标记为 TriggerRetry + Attempt=2，
	// 再次失败耗尽 MaxRetries=1 后恢复正常 12h 计划。
	if _, err := database.Exec(`UPDATE scheduled_tasks SET next_run_at = ? WHERE id = ?`, formatTime(time.Now().UTC().Add(-time.Second)), task.ID); err != nil {
		t.Fatal(err)
	}
	runner.Run(context.Background(), task.ID, TriggerSchedule)
	rc2 := <-handler.runCtxs
	if rc2.Attempt != 2 || rc2.Trigger != TriggerRetry {
		t.Fatalf("second run ctx = %+v, want Attempt=2 Trigger=retry", rc2)
	}
	after2, err := repo.Get(context.Background(), task.ID)
	if err != nil || after2 == nil || after2.NextRunAt == nil {
		t.Fatalf("after second run task=%+v err=%v", after2, err)
	}
	normalDelay := after2.NextRunAt.Sub(time.Now().UTC())
	if normalDelay < 11*time.Hour {
		t.Fatalf("expected ~12h normal schedule after retries exhausted, got %v", normalDelay)
	}
}
