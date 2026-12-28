// Copyright 2026, Asterisk4Magisk contributors
// SPDX-License-Identifier: LGPL-3.0

// Package powerhint defers optional work in a supervised ROOT core.
// Data paths and protocol timers must never wait on this package.
package powerhint

import (
	"context"
	"sync"
)

var state = struct {
	sync.Mutex
	deferred bool
	changed  chan struct{}
}{changed: make(chan struct{})}

func setDeferred(deferWork bool) {
	state.Lock()
	defer state.Unlock()
	if deferWork == state.deferred {
		return
	}
	state.deferred = deferWork
	close(state.changed)
	state.changed = make(chan struct{})
}

// State returns a consistent snapshot and a channel closed by the next transition.
func State() (bool, <-chan struct{}) {
	state.Lock()
	defer state.Unlock()
	return state.deferred, state.changed
}

func Deferred() bool {
	deferred, _ := State()
	return deferred
}

// Wait gates an already due task. Its caller owns the timer and retry policy.
func Wait(ctx context.Context) bool {
	for {
		deferred, changed := State()
		if !deferred {
			return ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-changed:
		}
	}
}
