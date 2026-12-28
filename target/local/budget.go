package local

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	eusocia "github.com/odvcencio/eusocia"
)

// budget is a spending limit on a region or step. Costs are known only when a
// step ends, so a budget cannot stop a step that is running. It stops the next
// one from starting.
type budget struct {
	parent *budget
	owner  string
	limit  int64
	spent  atomic.Int64
}

type budgetKey struct{}

func withBudget(ctx context.Context, owner string, limit *eusocia.Money) context.Context {
	if limit == nil || limit.Micros < 0 || (limit.Currency != "" && !strings.EqualFold(limit.Currency, "USD")) {
		return ctx
	}
	parent, _ := ctx.Value(budgetKey{}).(*budget)
	return context.WithValue(ctx, budgetKey{}, &budget{parent: parent, owner: owner, limit: limit.Micros})
}

// withMeter adds up what the work under ctx costs, without limiting it.
func withMeter(ctx context.Context) (context.Context, *atomic.Int64) {
	parent, _ := ctx.Value(budgetKey{}).(*budget)
	meter := &budget{parent: parent, limit: -1}
	return context.WithValue(ctx, budgetKey{}, meter), &meter.spent
}

// spend adds a cost to the run and to every budget that covers ctx.
func (st *execState) spend(ctx context.Context, micros int64) {
	st.addCost(micros)
	b, _ := ctx.Value(budgetKey{}).(*budget)
	for ; b != nil; b = b.parent {
		b.spent.Add(micros)
	}
}

// overBudget returns an explanation when a budget that covers ctx is used up.
func overBudget(ctx context.Context) string {
	b, _ := ctx.Value(budgetKey{}).(*budget)
	for ; b != nil; b = b.parent {
		if spent := b.spent.Load(); b.limit >= 0 && spent > 0 && spent >= b.limit {
			return fmt.Sprintf("budget of %s for %s is used up (spent %s)", usd(b.limit), b.owner, usd(spent))
		}
	}
	return ""
}

func usd(micros int64) string {
	s := strings.TrimRight(fmt.Sprintf("%d.%06d", micros/1_000_000, micros%1_000_000), "0")
	if i := strings.IndexByte(s, '.'); len(s)-i < 3 {
		s += strings.Repeat("0", 3-(len(s)-i))
	}
	return "$" + s
}
