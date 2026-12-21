package executor

import (
	"context"
	"fmt"
	"slices"
	"sync"

	modelbudget "nekocode/agent/budget"
	"nekocode/tools/core"
	"nekocode/tools/execution"
	"nekocode/tools/taskbridge"
)

type indexedCall struct {
	idx  int
	call core.ToolCallItem
}

// A Batch runs an ordered subset of the calls admitted before agent filtering.
// The host may attach hooks and previews, but may not substitute another tool.
type Batch struct {
	executor *Executor
	names    []string
}

func rejectBatch(ctx context.Context, calls []core.ToolCallItem, reason string) []core.ToolCallResult {
	results := make([]core.ToolCallResult, len(calls))
	for i, call := range calls {
		results[i] = core.NotExecuted(ctx, call, "dispatch", reason)
	}
	return results
}

// AdmitBatch checks exclusivity once, before previews, task reservations or scheduling.
func (e *Executor) AdmitBatch(ctx context.Context, calls []core.ToolCallItem) (*Batch, []core.ToolCallResult) {
	b := &Batch{executor: e, names: make([]string, len(calls))}
	for i, c := range calls {
		b.names[i] = c.Name
		if len(calls) > 1 {
			if entry, err := e.registry.Lookup(c.Name); err == nil && entry.Standalone {
				return nil, rejectBatch(ctx, calls, fmt.Sprintf("%s must be called alone. No tools in this batch ran. Submit it separately.", c.Name))
			}
		}
	}
	return b, nil
}

func (e *Executor) ExecuteBatch(ctx context.Context, calls []core.ToolCallItem) []core.ToolCallResult {
	b, blocked := e.AdmitBatch(ctx, calls)
	if blocked != nil {
		return blocked
	}
	return b.Execute(ctx, calls)
}

func (b *Batch) Execute(ctx context.Context, calls []core.ToolCallItem) []core.ToolCallResult {
	names := b.names
	for _, call := range calls {
		i := slices.Index(names, call.Name)
		if i < 0 {
			return rejectBatch(ctx, calls, "tool not admitted in this batch")
		}
		names = names[i+1:]
	}
	e := b.executor
	ctx = execution.WithBatchFileVersions(ctx)
	ordinary, tasks, sequential := e.partitionCalls(calls)
	results := make([]core.ToolCallResult, len(calls))
	e.executeParallel(ctx, ordinary, tasks, results)
	e.executeSequential(ctx, sequential, results)
	return results
}

func (e *Executor) partitionCalls(calls []core.ToolCallItem) (ordinary, tasks, sequential []indexedCall) {
	for i, c := range calls {
		// Workers and tool implementations own their argument containers. Calls
		// may share caller maps, including a delegated target nested in Args.
		c.Args = cloneToolArgs(c.Args)
		c.EffectiveArgs = cloneToolArgs(c.EffectiveArgs)
		item := indexedCall{idx: i, call: c}
		t, err := e.registry.Get(c.Name)
		switch {
		case err != nil || t.ExecutionMode(c.Args) != core.ModeParallel:
			sequential = append(sequential, item)
		case c.Name == "task":
			tasks = append(tasks, item)
		default:
			ordinary = append(ordinary, item)
		}
	}
	return ordinary, tasks, sequential
}

func (e *Executor) executeParallel(ctx context.Context, ordinary, tasks []indexedCall, results []core.ToolCallResult) {
	if len(tasks) == 0 {
		e.executeWorkers(ctx, ordinary, results, 16)
		return
	}
	taskCtx := modelbudget.WithParallelWorkers(ctx, len(tasks))
	var wg sync.WaitGroup
	e.fnMu.RLock()
	limit := e.maxConcurrentTasks
	e.fnMu.RUnlock()
	if limit <= 0 {
		limit = taskbridge.DefaultMaxConcurrentTasks
	}
	if len(ordinary) == 0 {
		e.executeWorkers(taskCtx, tasks, results, limit)
		return
	}
	wg.Go(func() { e.executeWorkers(taskCtx, tasks, results, limit) })
	e.executeWorkers(ctx, ordinary, results, 16)
	wg.Wait()
}

// A bounded worker pool keeps waiting tasks out of the ordinary tool pool and
// consumes the input queue in order without one goroutine per queued call.
func (e *Executor) executeWorkers(ctx context.Context, calls []indexedCall, results []core.ToolCallResult, limit int) {
	if len(calls) == 0 {
		return
	}
	run := func(ic indexedCall) {
		if err := ctx.Err(); err != nil {
			results[ic.idx] = core.NotExecuted(ctx, ic.call, "dispatch", err.Error())
		} else {
			results[ic.idx] = e.executeOne(ctx, ic.call)
		}
		if cb := ic.call.Hooks.Task; ic.call.Name == "task" && cb != nil && cb.Finish != nil {
			status := "completed"
			if ctx.Err() != nil || results[ic.idx].NonExecution.Outcome == "cancelled" {
				status = "interrupted"
			} else if results[ic.idx].Error != "" {
				status = "failed"
			}
			child := cb.Finish(status)
			if len(results[ic.idx].Evidence.Executions) != 0 {
				results[ic.idx].Evidence.Task = child
			}
		}
	}
	if len(calls) == 1 || limit == 1 {
		for _, ic := range calls {
			run(ic)
		}
		return
	}
	var wg sync.WaitGroup
	jobs := make(chan indexedCall)
	for range min(limit, len(calls)) {
		wg.Go(func() {
			for ic := range jobs {
				run(ic)
			}
		})
	}
	for _, ic := range calls {
		jobs <- ic
	}
	close(jobs)
	wg.Wait()
}

func (e *Executor) executeSequential(ctx context.Context, calls []indexedCall, results []core.ToolCallResult) {
	for _, c := range calls {
		e.emitPreview(ctx, c.call, "")
		results[c.idx] = e.executeOne(ctx, c.call)
	}
}

// cloneToolArgs detaches JSON-shaped containers without serializing opaque
// runtime values such as task callbacks. Preserve nil versus empty lists.
func cloneToolArgs(args map[string]any) map[string]any {
	if args == nil {
		return nil
	}
	cloned := make(map[string]any, len(args))
	for key, value := range args {
		cloned[key] = cloneToolArg(value)
	}
	return cloned
}

func cloneToolArg(value any) any {
	switch value := value.(type) {
	case map[string]any:
		return cloneToolArgs(value)
	case []any:
		if value == nil {
			return []any(nil)
		}
		cloned := make([]any, len(value))
		for i, item := range value {
			cloned[i] = cloneToolArg(item)
		}
		return cloned
	case []string:
		if value == nil {
			return []string(nil)
		}
		cloned := make([]string, len(value))
		copy(cloned, value)
		return cloned
	default:
		return value
	}
}
