package task

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/taskbridge"
)

func TestTaskResumePassesIdentityAndReturnsIt(t *testing.T) {
	tool := NewTaskTool()
	tool.Wire(func(_ context.Context, spec taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
		if spec.ResumeID != "saved" || spec.Skills != nil {
			t.Fatalf("resume spec=%+v", spec)
		}
		return &taskbridge.TaskResult{ID: "saved", Content: "continued"}, nil
	})
	args := map[string]any{"profile": "explore", "prompt": "continue", "resume_id": "saved"}
	out, err := tool.Execute(context.Background(), args)
	if err != nil || !strings.Contains(out.Text, "[Subagent ID: saved]") {
		t.Fatalf("output=%+v err=%v", out, err)
	}
	for _, invalid := range []any{nil, "", 42} {
		args["resume_id"] = invalid
		if _, err := tool.Execute(context.Background(), args); err == nil {
			t.Fatal("invalid resume ID accepted")
		}
	}
}

func TestTaskToolPassesComposedSpec(t *testing.T) {
	tk := &TaskTool{}
	var got taskbridge.TaskSpec
	tk.Wire(func(ctx context.Context, spec taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
		got = spec
		if taskbridge.TaskIDFromCtx(ctx) != "sub-test" {
			t.Fatal("subagent identity not forwarded")
		}
		return &taskbridge.TaskResult{Content: "done"}, nil
	})
	out, err := tk.Execute(core.Invocation{Task: &core.TaskCallback{ID: "sub-test"}}.WithContext(context.Background()), map[string]any{"title": "Review auth", "max_steps": 15, "profile": "explore", "skills": []any{"check", "hunt"}, "prompt": "review"})
	if err != nil || out.Render() != "done" {
		t.Fatalf("Execute() = %q, %v", out.Render(), err)
	}
	want := taskbridge.TaskSpec{MaxSteps: 15, Title: "Review auth", Profile: "explore", Skills: []string{"check", "hunt"}, Prompt: "review"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("spec = %+v, want %+v", got, want)
	}
}

func TestBatchToolAcceptsTitleAndChecksLength(t *testing.T) {
	tool := &BatchTool{}
	var gotShared map[string]any
	ctx := core.Invocation{Batch: func(_ context.Context, shared map[string]any, _ []taskbridge.BatchItem) (core.ToolOutput, error) {
		gotShared = shared
		return core.ToolOutput{Text: "ok"}, nil
	}}.WithContext(context.Background())
	items := []any{map[string]any{"id": "one", "input": "a.go"}}
	if _, err := tool.Execute(ctx, map[string]any{"title": "Audit", "profile": "explore", "prompt": "review", "items": items}); err != nil {
		t.Fatalf("task_batch rejected title: %v", err)
	}
	if gotShared["title"] != "Audit" {
		t.Fatalf("shared title = %v, want Audit", gotShared["title"])
	}
	if _, err := tool.Execute(ctx, map[string]any{"title": strings.Repeat("x", 81), "profile": "explore", "prompt": "review", "items": items}); err == nil {
		t.Fatal("expected overlong title error")
	}
}

func TestBatchToolAllowsOmittedPromptWhenAllItemsHaveInstructions(t *testing.T) {
	tool := &BatchTool{}
	var gotShared map[string]any
	ctx := core.Invocation{Batch: func(_ context.Context, shared map[string]any, _ []taskbridge.BatchItem) (core.ToolOutput, error) {
		gotShared = shared
		return core.ToolOutput{Text: "ok"}, nil
	}}.WithContext(context.Background())

	if _, err := tool.Execute(ctx, map[string]any{
		"profile": "explore",
		"items":   []any{map[string]any{"id": "one", "input": "a.go", "instructions": "audit a"}},
	}); err != nil {
		t.Fatalf("expected omitted prompt with per-item instructions to succeed: %v", err)
	}
	if gotShared["prompt"] != "" {
		t.Fatalf("shared prompt = %#v, want empty string", gotShared["prompt"])
	}
	if _, err := tool.Execute(ctx, map[string]any{
		"profile": "explore",
		"items":   []any{map[string]any{"id": "one", "input": "a.go"}},
	}); err == nil || !strings.Contains(err.Error(), "unless every item provides instructions") {
		t.Fatalf("expected descriptive missing prompt error, got: %v", err)
	}
}

func TestTaskValidationFailureSkipsSubAgentEnd(t *testing.T) {
	tool := NewTaskTool()
	tool.Wire(func(context.Context, taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
		t.Fatal("runner must not be called on invalid args")
		return nil, nil
	})
	calledBegin, calledEvent := false, false
	ctx := core.Invocation{Task: &core.TaskCallback{
		Begin:    func(context.Context) error { calledBegin = true; return nil },
		Callback: func(protocol.StepEvent) { calledEvent = true },
	}}.WithContext(context.Background())
	if _, err := tool.Execute(ctx, map[string]any{}); err == nil {
		t.Fatal("expected missing prompt error")
	}
	if calledBegin || calledEvent {
		t.Fatalf("unexpected callbacks on validation failure: begin=%t event=%t", calledBegin, calledEvent)
	}
}

func TestAttemptLimitIsDeclaredOncePerTool(t *testing.T) {
	for _, tool := range []interface{ Parameters() []core.Parameter }{NewTaskTool(), NewSubmitTool()} {
		count := 0
		for _, p := range tool.Parameters() {
			if p.Name == "max_steps" && p.Type == "integer" {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("%T declares %d attempt limits", tool, count)
		}
	}
}

func TestTaskToolPublishesActualTerminalStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status taskbridge.TaskStatus
		err    error
		want   string
	}{
		{"completed", taskbridge.TaskStatusCompleted, nil, "completed"},
		{"partial", taskbridge.TaskStatusPartial, nil, "partial"},
		{"failed-save", taskbridge.TaskStatusPartial, errors.New("save failed"), "failed"},
		{"provider timeout", taskbridge.TaskStatusPartial, context.DeadlineExceeded, "failed"},
		{"provider cancelled", taskbridge.TaskStatusPartial, context.Canceled, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := NewTaskTool()
			tool.Wire(func(context.Context, taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
				return &taskbridge.TaskResult{Status: tc.status}, tc.err
			})
			var terminal protocol.StepEvent
			_, _ = tool.Execute(core.Invocation{Task: &core.TaskCallback{Callback: func(ev protocol.StepEvent) { terminal = ev }}}.WithContext(context.Background()), map[string]any{"profile": "explore", "prompt": "inspect"})
			if terminal.Action != protocol.StepActionSubAgentEnd || terminal.SubAgentStatus != tc.want {
				t.Fatalf("terminal=%+v", terminal)
			}
		})
	}
}

func TestTaskToolPublishesSummaryWithActualTerminalError(t *testing.T) {
	for _, cause := range []error{nil, errors.New("save failed"), context.DeadlineExceeded, context.Canceled} {
		tool := NewTaskTool()
		tool.Wire(func(context.Context, taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
			return &taskbridge.TaskResult{Summary: protocol.RunSummary{StepCount: 3, StopReason: "step_limit"}, Status: taskbridge.TaskStatusPartial}, cause
		})
		var terminal protocol.StepEvent
		_, _ = tool.Execute(core.Invocation{Task: &core.TaskCallback{Callback: func(ev protocol.StepEvent) { terminal = ev }}}.WithContext(t.Context()), map[string]any{"profile": "explore", "prompt": "inspect"})
		want := "step_limit"
		if cause != nil {
			want = "execution_error"
		}
		if terminal.Summary == nil || terminal.Summary.StopReason != want || terminal.Summary.StepCount != 3 {
			t.Fatalf("terminal=%+v", terminal)
		}
	}
}

func TestTaskToolResultAndErrorContract(t *testing.T) {
	cause := errors.New("request budget exceeded")
	for _, tc := range []struct {
		name      string
		status    taskbridge.TaskStatus
		err       error
		wantError bool
		partial   bool
	}{
		{"completed", taskbridge.TaskStatusCompleted, nil, false, false},
		{"completed_with_error", taskbridge.TaskStatusCompleted, cause, true, false},
		{"partial", taskbridge.TaskStatusPartial, nil, false, true},
		{"partial_with_error", taskbridge.TaskStatusPartial, cause, true, true},
		{"cancelled", taskbridge.TaskStatusPartial, context.Canceled, true, true},
		{"failed", taskbridge.TaskStatusFailed, nil, true, false},
		{"failed_with_error", taskbridge.TaskStatusFailed, cause, true, false},
		{"invalid_status", taskbridge.TaskStatus(99), nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tk := NewTaskTool()
			tk.Wire(func(context.Context, taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
				return &taskbridge.TaskResult{Status: tc.status, Content: "available evidence"}, tc.err
			})
			output, err := tk.Execute(context.Background(), map[string]any{"profile": "explore", "prompt": "review"})
			if (err != nil) != tc.wantError || !strings.Contains(output.Text, "available evidence") {
				t.Fatalf("lost outcome: %+v, %v", output, err)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("lost error identity: %v", err)
			}
			if tc.partial && !strings.Contains(output.Text, "partial result") {
				t.Fatal("partial result was not labeled")
			}
		})
	}
}

func TestTaskToolRequiresProfile(t *testing.T) {
	tk := &TaskTool{}
	tk.Wire(func(context.Context, taskbridge.TaskSpec) (*taskbridge.TaskResult, error) { return nil, nil })
	_, err := tk.Execute(context.Background(), map[string]any{"prompt": "test"})
	if err == nil || !strings.Contains(err.Error(), "profile") {
		t.Fatalf("error = %v, want missing profile", err)
	}
}

func TestTaskResumeAllowsOmittedProfile(t *testing.T) {
	tool := NewTaskTool()
	tool.Wire(func(_ context.Context, spec taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
		if spec.ResumeID != "saved" || spec.Profile != "" {
			t.Fatalf("resume must resolve saved profile in runner: %+v", spec)
		}
		return &taskbridge.TaskResult{ID: "saved", Content: "continued"}, nil
	})
	if _, err := tool.Execute(t.Context(), map[string]any{"resume_id": "saved", "prompt": "continue"}); err != nil {
		t.Fatal(err)
	}
	for _, parameter := range tool.Parameters() {
		if parameter.Name == "profile" && parameter.Required {
			t.Fatal("schema requires profile even for resume")
		}
	}
}

func TestCommittedSubagentCompletionSurvivesLateParentCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tool := NewTaskTool()
	tool.Wire(func(context.Context, taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
		cancel()
		return &taskbridge.TaskResult{Status: taskbridge.TaskStatusCompleted, Summary: protocol.RunSummary{StopReason: "completed"}}, nil
	})
	var terminal protocol.StepEvent
	_, err := tool.Execute(core.Invocation{Task: &core.TaskCallback{Callback: func(e protocol.StepEvent) { terminal = e }}}.WithContext(ctx), map[string]any{"profile": "explore", "prompt": "inspect"})
	if err != nil || terminal.SubAgentStatus != "completed" || terminal.Summary == nil || terminal.Summary.StopReason != "completed" {
		t.Fatalf("event=%+v err=%v", terminal, err)
	}
}

func TestSharedTaskSpecValidation(t *testing.T) {
	for _, extra := range []map[string]any{
		{"max_steps": taskbridge.MaxRequestedSteps + 1}, {"skills": []string{""}}, {"skills": []any{""}}, {"isolation": "invalid"},
	} {
		extra["prompt"] = "review"
		extra["profile"] = "worker"
		if _, err := parseTaskSpec(extra, singleTask); err == nil {
			t.Fatal(extra)
		}
	}
	for _, kind := range []taskKind{singleTask, batchTask, backgroundTask} {
		sample := map[string]any{"prompt": "review", "isolation": "snapshot"}
		if kind != backgroundTask {
			sample["profile"] = "worker"
		}
		spec, err := parseTaskSpec(sample, kind)
		if err != nil || spec.Isolation != "snapshot" {
			t.Fatalf("kind=%d snapshot rejected: spec=%+v err=%v", kind, spec, err)
		}
	}
	args := map[string]any{"prompt": "review", "inputs": []string{"a", "b", "c", "d", "e", "f", "g", "h"}, "after": []string{"task"}}
	if _, err := parseTaskSpec(args, backgroundTask); err == nil {
		t.Fatal("combined input limit ignored")
	}
}

func TestTaskCancellationPrecedence(t *testing.T) {
	for _, tc := range []struct{ reason, status, stop string }{
		{"cancelled", "interrupted", "cancelled"},
		{"", "interrupted", ""},
		{"step_limit", "failed", "execution_error"},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		tool := NewTaskTool()
		tool.Wire(func(context.Context, taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
			cancel()
			return &taskbridge.TaskResult{Status: taskbridge.TaskStatusPartial, Summary: protocol.RunSummary{StopReason: tc.reason}}, context.Canceled
		})
		var end protocol.StepEvent
		ctx = core.Invocation{Task: &core.TaskCallback{Callback: func(ev protocol.StepEvent) { end = ev }}}.WithContext(ctx)
		_, err := tool.Execute(ctx, map[string]any{"profile": "explore", "prompt": "inspect"})
		cancel()
		if err == nil || !end.IsError || end.SubAgentStatus != tc.status || (end.Summary == nil) != (tc.stop == "") || end.Summary != nil && end.Summary.StopReason != tc.stop {
			t.Fatalf("reason %q end=%+v summary=%+v err=%v", tc.reason, end, end.Summary, err)
		}
	}
}
