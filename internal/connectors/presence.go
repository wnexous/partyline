package connectors

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// PresenceIdle is how long a connection's account stays available after Partyline made it so and nothing
// was sent through the connection (TP-03a).
const PresenceIdle = 3 * time.Minute

// presenceTimeout bounds one presence call to the platform.
const presenceTimeout = 15 * time.Second

// Presence keeps the accounts of connections available while their AI writes through them, and makes an
// account unavailable again once it was idle for PresenceIdle, but only one Partyline made available
// (TP-03a, TP-03b): while a linked WhatsApp device is available, the phone of the number gets no push
// notifications, so it must not stay online.
type Presence struct {
	set  func(ctx context.Context, connectorID string, available bool) error
	now  func() time.Time
	idle time.Duration
	log  *slog.Logger

	mu    sync.Mutex
	conns map[string]*presenceState
}

// presenceState is what Partyline did to the presence of one connection's account.
type presenceState struct {
	// last is the last outbound activity on the connection, or the explicit available.
	last time.Time
}

// PresenceDeps are the collaborators of Presence.
type PresenceDeps struct {
	// Set sets a running connection's presence: the Manager's SetPresence.
	Set func(ctx context.Context, connectorID string, available bool) error
	// Now returns the current time; defaults to time.Now.
	Now func() time.Time
	// Idle is how long an account Partyline made available stays so without activity; defaults to
	// PresenceIdle.
	Idle   time.Duration
	Logger *slog.Logger
}

// NewPresence returns a Presence; Sweep makes idle accounts unavailable.
func NewPresence(d PresenceDeps) *Presence {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Idle <= 0 {
		d.Idle = PresenceIdle
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Presence{set: d.Set, now: d.Now, idle: d.Idle, log: d.Logger, conns: map[string]*presenceState{}}
}

// Active records outbound activity on a connection whose sends type (TP-03a): the account is made available
// first, unless Partyline already did and it has not been idle since; the idle window starts again. A
// platform without presence, or a failure, is no failure of the send.
func (p *Presence) Active(ctx context.Context, connectorID string) {
	if p == nil {
		return
	}
	now := p.now()
	p.mu.Lock()
	st, ours := p.conns[connectorID]
	if ours && now.Sub(st.last) < p.idle {
		st.last = now
		p.mu.Unlock()
		return
	}
	p.conns[connectorID] = &presenceState{last: now} // claimed, so a concurrent send does not ask too
	p.mu.Unlock()
	if err := p.call(ctx, connectorID, true); err != nil {
		p.forget(connectorID)
	}
}

// Set shows the account available or not, as the AI asked (TP-03b). An account made available falls back
// to unavailable after the idle window, like one Partyline made available for a send.
func (p *Presence) Set(ctx context.Context, connectorID string, available bool) error {
	if err := p.call(ctx, connectorID, available); err != nil {
		if !available && isUnsupported(err) {
			p.forget(connectorID) // nothing to fall back from: the platform cannot
		}
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if available {
		p.conns[connectorID] = &presenceState{last: p.now()}
	} else {
		delete(p.conns, connectorID)
	}
	return nil
}

// Sweep makes unavailable every account Partyline made available that has been idle for the window
// (TP-03a). A platform that cannot is told once and forgotten; a failure is tried again after another
// window. The Sends worker calls it on every poll.
func (p *Presence) Sweep(ctx context.Context) {
	if p == nil {
		return
	}
	now := p.now()
	var idle []string
	p.mu.Lock()
	for id, st := range p.conns {
		if now.Sub(st.last) >= p.idle {
			idle = append(idle, id)
			st.last = now // a failure is tried again after another window
		}
	}
	p.mu.Unlock()
	for _, id := range idle {
		err := p.call(ctx, id, false)
		switch {
		case err == nil:
			p.forget(id)
		case isUnsupported(err) || errors.Is(err, ErrNotRunning):
			// A stopped connection is offline anyway; a platform that cannot go unavailable stays as it is.
			p.log.Info("connectors: the account stays available: the platform cannot mark it unavailable",
				"connector_id", id)
			p.forget(id)
		default:
			p.log.Warn("connectors: marking the account unavailable failed", "connector_id", id)
		}
	}
}

// Available tells whether Partyline made the connection's account available and has not made it
// unavailable since.
func (p *Presence) Available(connectorID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.conns[connectorID]
	return ok
}

func (p *Presence) call(ctx context.Context, connectorID string, available bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), presenceTimeout)
	defer cancel()
	return p.set(ctx, connectorID, available)
}

func (p *Presence) forget(connectorID string) {
	p.mu.Lock()
	delete(p.conns, connectorID)
	p.mu.Unlock()
}

// isUnsupported tells whether err says the platform cannot do what was asked.
func isUnsupported(err error) bool {
	var unsupported *UnsupportedError
	return errors.As(err, &unsupported) || errors.Is(err, ErrPresenceUnsupported)
}
