package main

import (
	"fmt"
	"runtime"
	"sync/atomic"

	"github.com/belak/jeeves/internal/core"
)

// planAll works out the changes to the items, one per CPU at once, since
// measuring is slow. done gets each result in the items' order.
func (a *app) planAll(
	library *core.Library, items []string, done func(*core.Plan, error),
) {
	var finished atomic.Int64
	if len(items) > 1 {
		library.Progress = func(message string) {
			a.progress.show(fmt.Sprintf("%d of %d: %s",
				finished.Load()+1, len(items), message))
		}
	}
	type result struct {
		plan *core.Plan
		err  error
	}
	results := make([]chan result, len(items))
	for i := range results {
		results[i] = make(chan result, 1)
	}
	go func() {
		slots := make(chan struct{}, runtime.NumCPU())
		for i, item := range items {
			slots <- struct{}{}
			go func() {
				plan, err := library.Plan(item)
				finished.Add(1)
				results[i] <- result{plan, err}
				<-slots
			}()
		}
	}()
	for _, each := range results {
		got := <-each
		a.progress.during(func() {
			if got.err == nil {
				a.warnUnmanaged(got.plan)
			}
			done(got.plan, got.err)
		})
	}
}
