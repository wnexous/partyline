package connectortest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/wnexous/partyline/internal/connectors"
)

// manners is what an Instance does about typing, presence and read receipts (TP-01, TP-03, TP-04): it
// records every call, in one trace with the sends, so that a test sees their order.
type manners struct {
	mu        sync.Mutex
	typings   []connectors.Typing
	typingErr error
	// gate, when set, holds every Typing until it is closed (HoldTyping).
	gate        chan struct{}
	presences   []bool
	presenceErr error
	reads       []connectors.ReadReceipt
	readErr     error
	trace       []string
	typed       chan connectors.Typing
}

func (m *manners) note(entry string) {
	m.mu.Lock()
	m.trace = append(m.trace, entry)
	m.mu.Unlock()
}

// Typing implements connectors.Typist: it records t (see WaitTyping) and returns at once, or once
// ReleaseTyping is called while HoldTyping is on, or with SetTypingError's error. It never waits for
// t.Duration.
func (i *Instance) Typing(ctx context.Context, t connectors.Typing) error {
	i.m.mu.Lock()
	i.m.typings = append(i.m.typings, t)
	i.m.trace = append(i.m.trace, "typing "+t.ChatID)
	gate, err := i.m.gate, i.m.typingErr
	i.m.mu.Unlock()
	select {
	case i.m.typed <- t:
	default:
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

// HoldTyping makes every later Typing wait until ReleaseTyping: a typing indicator still showing.
func (i *Instance) HoldTyping() {
	i.m.mu.Lock()
	i.m.gate = make(chan struct{})
	i.m.mu.Unlock()
}

// ReleaseTyping lets the Typing calls held by HoldTyping, and later ones, return.
func (i *Instance) ReleaseTyping() {
	i.m.mu.Lock()
	if i.m.gate != nil {
		close(i.m.gate)
		i.m.gate = nil
	}
	i.m.mu.Unlock()
}

// WaitTyping waits for the next Typing call and returns it.
func (i *Instance) WaitTyping(t testing.TB) connectors.Typing {
	t.Helper()
	select {
	case ty := <-i.m.typed:
		return ty
	case <-time.After(Timeout):
		t.Fatalf("connector %s: no typing was shown", i.ID)
		return connectors.Typing{}
	}
}

// Typings returns every Typing call so far.
func (i *Instance) Typings() []connectors.Typing {
	i.m.mu.Lock()
	defer i.m.mu.Unlock()
	return append([]connectors.Typing(nil), i.m.typings...)
}

// SetTypingError makes later Typing calls fail with err (nil restores success).
func (i *Instance) SetTypingError(err error) {
	i.m.mu.Lock()
	i.m.typingErr = err
	i.m.mu.Unlock()
}

// SetPresence implements connectors.Presencer: it records the state asked for, or fails with
// SetPresenceError's error.
func (i *Instance) SetPresence(_ context.Context, available bool) error {
	i.m.mu.Lock()
	defer i.m.mu.Unlock()
	if i.m.presenceErr != nil {
		return i.m.presenceErr
	}
	i.m.presences = append(i.m.presences, available)
	state := "unavailable"
	if available {
		state = "available"
	}
	i.m.trace = append(i.m.trace, "presence "+state)
	return nil
}

// Presences returns the presence states set so far (true: available).
func (i *Instance) Presences() []bool {
	i.m.mu.Lock()
	defer i.m.mu.Unlock()
	return append([]bool(nil), i.m.presences...)
}

// SetPresenceError makes later SetPresence calls fail with err (nil restores success).
func (i *Instance) SetPresenceError(err error) {
	i.m.mu.Lock()
	i.m.presenceErr = err
	i.m.mu.Unlock()
}

// MarkRead implements connectors.ReadMarker: it records r, or fails with SetReadError's error.
func (i *Instance) MarkRead(_ context.Context, r connectors.ReadReceipt) error {
	i.m.mu.Lock()
	defer i.m.mu.Unlock()
	if i.m.readErr != nil {
		return i.m.readErr
	}
	i.m.reads = append(i.m.reads, r)
	i.m.trace = append(i.m.trace, "read "+r.ChatID)
	return nil
}

// Reads returns the read receipts sent so far.
func (i *Instance) Reads() []connectors.ReadReceipt {
	i.m.mu.Lock()
	defer i.m.mu.Unlock()
	return append([]connectors.ReadReceipt(nil), i.m.reads...)
}

// SetReadError makes later MarkRead calls fail with err (nil restores success).
func (i *Instance) SetReadError(err error) {
	i.m.mu.Lock()
	i.m.readErr = err
	i.m.mu.Unlock()
}

// Trace returns the typing, presence, read receipt and successful send calls so far, in order:
// "typing <chat>", "presence available", "read <chat>", "send <chat> <text>".
func (i *Instance) Trace() []string {
	i.m.mu.Lock()
	defer i.m.mu.Unlock()
	return append([]string(nil), i.m.trace...)
}
