package connectors

import "sync"

// lanes lets one send at a time go out to each chat, in the order the sends joined their chat's lane
// (TP-02a): a send waits for the sends to its chat before it, never for those to other chats. A lane exists
// while a send holds it or waits for it.
type lanes struct {
	mu   sync.Mutex
	busy map[string]*lane
}

// lane is the queue of one chat: the turns of the sends waiting for it, oldest first.
type lane struct {
	waiting []chan struct{}
}

// turn is a send's place in its chat's lane: wait blocks until it is the send's turn, and release (called
// exactly once, after wait) hands the lane to the next send.
type turn struct {
	l      *lanes
	chatID string
	ready  chan struct{}
	once   sync.Once
}

// join takes the next place in the chat's lane without waiting: the order in which sends join is the order
// in which they go out.
func (l *lanes) join(chatID string) *turn {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.busy == nil {
		l.busy = map[string]*lane{}
	}
	t := &turn{l: l, chatID: chatID, ready: make(chan struct{})}
	ln, held := l.busy[chatID]
	if !held {
		l.busy[chatID] = &lane{}
		close(t.ready)
		return t
	}
	ln.waiting = append(ln.waiting, t.ready)
	return t
}

// wait blocks until it is the send's turn.
func (t *turn) wait() { <-t.ready }

// release hands the chat's lane to the send that waited longest, or frees it.
func (t *turn) release() {
	t.once.Do(func() {
		l := t.l
		l.mu.Lock()
		defer l.mu.Unlock()
		ln := l.busy[t.chatID]
		if len(ln.waiting) == 0 {
			delete(l.busy, t.chatID)
			return
		}
		next := ln.waiting[0]
		ln.waiting = ln.waiting[1:]
		close(next)
	})
}

// queued is how many sends hold or wait for the chat's lane.
func (l *lanes) queued(chatID string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	ln, held := l.busy[chatID]
	if !held {
		return 0
	}
	return 1 + len(ln.waiting)
}
