// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

import (
	"sync"
	"time"
)

const maxSubs = 32

type event struct {
	sid     string
	name    string
	ts      int64
	data    map[string]any
	dropped int
}

type sub struct {
	sid     string // filter, empty for all
	ch      chan event
	dropped int
}

// bus fans events out to subscribers; a subscriber that falls behind loses
// events (the next one carries the count) and never slows the sessions.
type bus struct {
	mu   sync.Mutex
	subs map[*sub]struct{}
}

func newBus() *bus { return &bus{subs: map[*sub]struct{}{}} }

func (b *bus) subscribe(sid string) *sub {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.subs) >= maxSubs {
		return nil
	}
	s := &sub{sid: sid, ch: make(chan event, 64)}
	b.subs[s] = struct{}{}
	return s
}

func (b *bus) unsubscribe(s *sub) {
	b.mu.Lock()
	delete(b.subs, s)
	b.mu.Unlock()
}

func (b *bus) publish(sid, name string, data map[string]any) {
	ev := event{sid: sid, name: name, ts: time.Now().UnixMilli(), data: data}
	b.mu.Lock()
	defer b.mu.Unlock()
	for s := range b.subs {
		if s.sid != "" && s.sid != sid {
			continue
		}
		e := ev
		e.dropped = s.dropped
		select {
		case s.ch <- e:
			s.dropped = 0
		default:
			s.dropped++
		}
	}
}
