// Copyright 2026, AsteriskBOX contributors
// SPDX-License-Identifier: LGPL-3.0

package dnsevents

import (
	"sync"

	D "github.com/miekg/dns"
)

const eventQueueCapacity = 64
const historyCapacity = 1000

func snapshotAnswers(records []D.RR) []D.RR {
	const maxRecords = 64
	const maxBytes = 8 * 1024
	if len(records) == 0 {
		return nil
	}
	answers := make([]D.RR, 0, min(len(records), maxRecords))
	remaining := maxBytes
	for _, record := range records[:cap(answers)] {
		size := D.Len(record)
		if size > remaining {
			break
		}
		remaining -= size
		answers = append(answers, D.Copy(record))
	}
	return answers
}

// Reserve formatter capacity before copying a response. The publisher and
// subscriber access history under the feed lock, independently of DNS replies.
type eventQueue struct {
	events   chan pendingEvent
	reserved chan struct{}
	done     chan struct{}
	history  []*historyEntry
	next     int
}

func newEventQueue() *eventQueue {
	return &eventQueue{
		events:   make(chan pendingEvent, eventQueueCapacity),
		reserved: make(chan struct{}, eventQueueCapacity),
		done:     make(chan struct{}),
		history:  make([]*historyEntry, 0, historyCapacity),
	}
}

func (q *eventQueue) reserve() bool {
	select {
	case q.reserved <- struct{}{}:
		return true
	default:
		return false
	}
}

func (q *eventQueue) run(publish func(*eventQueue, pendingEvent)) {
	for {
		select {
		case <-q.done:
			return
		case event := <-q.events:
			event.Upstream = event.origin.upstream()
			event.origin = Origin{}
			publish(q, event)
			<-q.reserved
		}
	}
}

// Snapshots outlive ring eviction. Each history entry owns just the answer
// data it needs and shares one formatted result across concurrent subscribers.
type historyEntry struct {
	once        sync.Once
	event       Event
	wireAnswers []D.RR
}

func (q *eventQueue) remember(event pendingEvent) {
	entry := &historyEntry{event: event.Event, wireAnswers: event.wireAnswers}
	if len(q.history) < historyCapacity {
		q.history = append(q.history, entry)
		return
	}
	q.history[q.next] = entry
	q.next = (q.next + 1) % historyCapacity
}

func (q *eventQueue) snapshot() []*historyEntry {
	history := make([]*historyEntry, 0, len(q.history))
	history = append(history, q.history[q.next:]...)
	return append(history, q.history[:q.next]...)
}

func formatHistory(history []*historyEntry) []Event {
	events := make([]Event, len(history))
	for i, entry := range history {
		entry.once.Do(func() {
			entry.event = pendingEvent{Event: entry.event, wireAnswers: entry.wireAnswers}.format()
			entry.wireAnswers = nil
		})
		events[i] = entry.event
	}
	return events
}

func sendLatest(listener chan Event, event Event) {
	select {
	case listener <- event:
	default:
		select {
		case <-listener:
		default:
		}
		listener <- event
	}
}
