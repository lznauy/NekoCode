package budget

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"

	"nekocode/protocol"
)

var ErrTokenLimit = errors.New("insufficient token budget for another model request")

type tokenLedger struct {
	mu    sync.Mutex
	usage protocol.TokenBudget
}
type ledgerKey struct{}
type ceilingKey struct{}

// TighterTokenCeiling combines two limits. Nonpositive values impose no cap.
func TighterTokenCeiling(a, b int64) int64 {
	if a <= 0 || b <= 0 {
		return max(0, a, b)
	}
	return min(a, b)
}

// WithTokenCeiling sets a per-run and per-attempt host ceiling, independent
// of the shared model-call budget. A role cannot relax a host ceiling.
func WithTokenCeiling(ctx context.Context, n int64) context.Context {
	if current := TokenCeiling(ctx); TighterTokenCeiling(current, n) == current {
		return ctx
	}
	return context.WithValue(ctx, ceilingKey{}, n)
}

func TokenCeiling(ctx context.Context) int64 {
	limit, _ := ctx.Value(ceilingKey{}).(int64)
	return limit
}

func Tokens(ctx context.Context) protocol.TokenBudget {
	l, _ := ctx.Value(ledgerKey{}).(*tokenLedger)
	if l == nil {
		return protocol.TokenBudget{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.usage
}

// InheritTokens transfers policy only. A detached worker must not hold or
// charge its parent's ledger, which can outlive the foreground request.
func InheritTokens(parent context.Context) func(context.Context) context.Context {
	host := TokenCeiling(parent)
	limit := Tokens(parent).Limit
	return func(ctx context.Context) context.Context {
		ctx = WithTokenCeiling(ctx, host)
		if limit == 0 {
			return ctx
		}
		return context.WithValue(ctx, ledgerKey{}, &tokenLedger{usage: protocol.TokenBudget{Limit: limit, Source: "inherited"}})
	}
}

// ResolveTokenBudget returns the starting budget without opening a ledger.
// An explicit zero disables role inheritance. The host wins ties.
func ResolveTokenBudget(ctx context.Context, role *int) protocol.TokenBudget {
	var u protocol.TokenBudget
	if role != nil && *role >= 0 {
		u.Limit, u.Source = int64(*role), "role"
	} else {
		u.Limit, u.Source = Tokens(ctx).Limit, "inherited"
	}
	host := TokenCeiling(ctx)
	u.Limit = TighterTokenCeiling(host, u.Limit)
	if u.Limit == 0 {
		return protocol.TokenBudget{}
	}
	if u.Limit == host {
		u.Source = "host"
	}
	return u
}

// BeginTokens creates a fresh ledger. Only the next request is blocked
// after a final overage.
func BeginTokens(ctx context.Context, role *int) context.Context {
	var l *tokenLedger
	if u := ResolveTokenBudget(ctx, role); u.Limit > 0 {
		l = &tokenLedger{usage: u}
	}
	return context.WithValue(ctx, ledgerKey{}, l)
}

// ChargeTokens records settled provider usage once for the shared connection
// and per-run ledger. Estimates apply only to capped runs. Without a
// callback, treat the supplied total as an estimate, with a minimum of one.
func ChargeTokens(ctx context.Context, total int, reported bool, estimate func() int) {
	if ctx == nil {
		return
	}
	FromContext(ctx).ObserveTokens(total, reported)
	l, _ := ctx.Value(ledgerKey{}).(*tokenLedger)
	if l == nil {
		return
	}
	if !reported {
		if estimate != nil {
			total = estimate()
		}
		total = max(1, total)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	n := min(math.MaxInt64-l.usage.Used, int64(max(0, total)))
	l.usage.Used += n
	if !reported {
		l.usage.Estimated += n
	}
	l.usage.Overage = max(0, l.usage.Used-l.usage.Limit)
}

func CheckTokens(ctx context.Context) error {
	return checkInput(ctx, 0)
}

func checkInput(ctx context.Context, input int) error {
	u := Tokens(ctx)
	if u.Limit > 0 && int64(max(0, input)) >= u.Limit-u.Used {
		return ErrTokenLimit
	}
	return nil
}

func TokenNotice(ctx context.Context) string {
	u := Tokens(ctx)
	if u.Limit == 0 {
		return ""
	}
	return fmt.Sprintf("[Token budget] %d of %d input + output tokens used (%d estimated). Finish within the remaining budget. No additional request after exhaustion.", u.Used, u.Limit, u.Estimated)
}
