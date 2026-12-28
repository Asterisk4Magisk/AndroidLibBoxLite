// Copyright 2026, Asterisk4Magisk contributors
// SPDX-License-Identifier: LGPL-3.0

package powerhint

import "time"

// NextCheck leaves ticker resets and stops to the group's network pause,
// manual check and shutdown paths. While deferred, no worker waits on the
// ticker. Discard an overdue check on resume instead of probing every group.
func NextCheck(ticks <-chan time.Time, done <-chan struct{}) bool {
	for {
		deferred, changed := State()
		next := ticks
		if deferred {
			next = nil
		}
		select {
		case <-done:
			return false
		case <-changed:
			// Both transitions can precede this worker being scheduled.
			select {
			case <-ticks:
			default:
			}
		case <-next:
			// A tick can race a reload or the start of a deferred period.
			select {
			case <-done:
				return false
			case <-changed:
			default:
				return true
			}
		}
	}
}
