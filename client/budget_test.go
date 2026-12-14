package client

import (
	"context"
	"errors"
	"testing"
)

func TestWatchBudgetScopeCancellationAndCleanup(t *testing.T) {
	const origin = "https://one.invalid"
	a, leaveA := borrowBudget(origin)
	same, leaveSame := borrowBudget(origin)
	other, leaveOther := borrowBudget("https://two.invalid")
	defer leaveOther()
	if same != a || other == a {
		t.Fatal("budgets not scoped to an origin")
	}
	for range cap(a.slots) {
		if err := a.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(same.acquire(ctx), context.Canceled) {
		t.Fatal("waiting watch did not unblock")
	}
	if err := other.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	other.release()
	leaveSame()
	for range cap(a.slots) {
		a.release()
	}
	leaveA()
	budgets.Lock()
	defer budgets.Unlock()
	if _, ok := budgets.byOrigin[origin]; ok {
		t.Fatal("origin leaked after last watcher left")
	}
}
