package util

import (
	"context"
	"errors"
)

// FlightGroup tracks in-progress calls by key. Its zero value is ready to use.
// The caller serializes registration and completion with the same lock, so it
// can coordinate both with external state such as a cache. Wait outside that lock.
type FlightGroup[K comparable, V any] struct {
	calls map[K]*Flight[V]
}

// Flight represents one call registered with a FlightGroup.
type Flight[V any] struct {
	done  chan struct{}
	value V
	err   error
}

// JoinOrStartLocked joins a pending call or registers a new one. The caller
// that receives leader=true performs the work and must finish the call once.
func (g *FlightGroup[K, V]) JoinOrStartLocked(key K) (call *Flight[V], leader bool) {
	if call := g.calls[key]; call != nil {
		return call, false
	}
	if g.calls == nil {
		g.calls = make(map[K]*Flight[V])
	}
	call = &Flight[V]{done: make(chan struct{})}
	g.calls[key] = call
	return call, true
}

// FinishLocked removes the leader's call for key and publishes its result to waiters.
// Pass the call returned by JoinOrStartLocked for that key.
// The value may be shared with multiple waiters and must be safe to share.
func (g *FlightGroup[K, V]) FinishLocked(key K, call *Flight[V], value V, err error) {
	call.value, call.err = value, err
	delete(g.calls, key)
	close(call.done)
}

// Wait returns independently on caller cancellation. When retry is true, the
// call failed with cancellation or a deadline and the waiter is still active.
// The waiter should reassess its request before trying again.
func (c *Flight[V]) Wait(ctx context.Context) (value V, err error, retry bool) {
	select {
	case <-ctx.Done():
		return value, ctx.Err(), false
	case <-c.done:
		if err := ctx.Err(); err != nil {
			return value, err, false
		}
		retry := errors.Is(c.err, context.Canceled) || errors.Is(c.err, context.DeadlineExceeded)
		return c.value, c.err, retry
	}
}
