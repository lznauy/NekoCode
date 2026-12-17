package taskbridge

import (
	"context"
	"nekocode/protocol"
)

// ResultNotReadyError reports a valid task whose selected attempt has not
// reached a terminal state yet. Callers can surface this as status, not as a
// failed tool execution.
type ResultNotReadyError = protocol.ResultNotReadyError

const MaxResultPage = protocol.MaxResultPage

type ResultQuery = protocol.ResultQuery
type ResultPage = protocol.ResultPage

type ResultReader func(context.Context, ResultQuery) (ResultPage, error)

// InvalidSubmission identifies a rejected request with no worker side effects.
type InvalidSubmission struct{ Err error }

func (e *InvalidSubmission) Error() string { return e.Err.Error() }
func (e *InvalidSubmission) Unwrap() error { return e.Err }

type resultBudgetKey struct{}

func WithResultByteBudget(ctx context.Context, n int) context.Context {
	return context.WithValue(ctx, resultBudgetKey{}, n)
}
func ResultByteBudget(ctx context.Context, limit int) int {
	if n, ok := ctx.Value(resultBudgetKey{}).(int); ok && n > 0 {
		return min(n, limit)
	}
	return limit
}
