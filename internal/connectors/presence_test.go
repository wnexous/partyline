package connectors_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/access"
	"github.com/wnexous/partyline/internal/connectors"
	"github.com/wnexous/partyline/internal/testkit"
)

// presenceCalls records the presence calls a Presence makes and answers them with err.
type presenceCalls struct {
	mu    sync.Mutex
	calls []string
	err   map[bool]error
}

func (p *presenceCalls) set(_ context.Context, id string, available bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := "unavailable"
	if available {
		state = "available"
	}
	p.calls = append(p.calls, id+" "+state)
	return p.err[available]
}

func (p *presenceCalls) list() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

func newPresence(t *testing.T, calls *presenceCalls) (*connectors.Presence, *testkit.Clock) {
	t.Helper()
	clock := testkit.NewClock(time.Now())
	return connectors.NewPresence(connectors.PresenceDeps{
		Set: calls.set, Now: clock.Now, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}), clock
}

// TP-03a: activity marks the account available once; while it keeps writing nothing more is asked; after
// 3 minutes without activity the account Partyline made available is made unavailable, and only once.
func TestPresenceIdleFallback(t *testing.T) {
	calls := &presenceCalls{}
	p, clock := newPresence(t, calls)
	ctx := context.Background()
	p.Active(ctx, "k1")
	clock.Advance(2 * time.Minute)
	p.Active(ctx, "k1")
	require.Equal(t, []string{"k1 available"}, calls.list())
	require.True(t, p.Available("k1"))

	clock.Advance(connectors.PresenceIdle - time.Second)
	p.Sweep(ctx)
	require.Equal(t, []string{"k1 available"}, calls.list(), "the window starts again at the last activity")
	clock.Advance(time.Second)
	p.Sweep(ctx)
	require.Equal(t, []string{"k1 available", "k1 unavailable"}, calls.list())
	require.False(t, p.Available("k1"))
	clock.Advance(time.Hour)
	p.Sweep(ctx)
	require.Len(t, calls.list(), 2)
}

// TP-03a: Partyline makes unavailable only an account it made available itself.
func TestPresenceFallsBackOnlyWhenPartylineMadeItAvailable(t *testing.T) {
	calls := &presenceCalls{err: map[bool]error{true: errors.New("platform down")}}
	p, clock := newPresence(t, calls)
	ctx := context.Background()
	p.Active(ctx, "k1") // the platform refused: Partyline did not make it available
	clock.Advance(time.Hour)
	p.Sweep(ctx)
	require.Equal(t, []string{"k1 available"}, calls.list())

	calls.err = map[bool]error{true: connectors.ErrPresenceUnsupported}
	p.Active(ctx, "k2") // a platform without presence
	clock.Advance(time.Hour)
	p.Sweep(ctx)
	require.Equal(t, []string{"k1 available", "k2 available"}, calls.list())
}

// TP-03b: an explicit available falls back to unavailable after the window; an explicit unavailable ends
// it at once and nothing falls back later.
func TestPresenceExplicit(t *testing.T) {
	calls := &presenceCalls{}
	p, clock := newPresence(t, calls)
	ctx := context.Background()
	require.NoError(t, p.Set(ctx, "k1", true))
	clock.Advance(connectors.PresenceIdle)
	p.Sweep(ctx)
	require.Equal(t, []string{"k1 available", "k1 unavailable"}, calls.list())

	require.NoError(t, p.Set(ctx, "k1", true))
	require.NoError(t, p.Set(ctx, "k1", false))
	clock.Advance(time.Hour)
	p.Sweep(ctx)
	require.Equal(t, []string{"k1 available", "k1 unavailable", "k1 available", "k1 unavailable"}, calls.list())
}

// TP-03a: a platform that cannot mark the account unavailable (WhatsApp through evolution-go) is told once
// and the account is not asked again; a failure of the platform is tried again after another window.
func TestPresenceFallbackWhenThePlatformCannot(t *testing.T) {
	calls := &presenceCalls{err: map[bool]error{false: &connectors.UnsupportedError{Reason: "cannot"}}}
	p, clock := newPresence(t, calls)
	ctx := context.Background()
	p.Active(ctx, "k1")
	clock.Advance(connectors.PresenceIdle)
	p.Sweep(ctx)
	clock.Advance(time.Hour)
	p.Sweep(ctx)
	require.Equal(t, []string{"k1 available", "k1 unavailable"}, calls.list())

	calls.err = map[bool]error{false: errors.New("platform down")}
	p.Active(ctx, "k2")
	clock.Advance(connectors.PresenceIdle)
	p.Sweep(ctx)
	p.Sweep(ctx)
	require.Equal(t, []string{"k1 available", "k1 unavailable", "k2 available", "k2 unavailable"}, calls.list(), "not again at once")
	calls.err = nil
	clock.Advance(connectors.PresenceIdle)
	p.Sweep(ctx)
	require.Len(t, calls.list(), 5)
	require.Equal(t, "k2 unavailable", calls.list()[4])
	require.False(t, p.Available("k2"))
}

// TP-03a: a send through a connection that types marks its account available before it types; a send of a
// connection that does not type sets no presence.
func TestSendsMarkTheAccountAvailableFirst(t *testing.T) {
	var presence *connectors.Presence
	f := newSendsFixture(t, func(d *connectors.SendsDeps) {
		presence = connectors.NewPresence(connectors.PresenceDeps{Set: d.Transport.SetPresence, Now: d.Now})
		d.Presence = presence
	})
	_, err := f.send("no typing")
	require.NoError(t, err)
	require.Empty(t, f.inst.Presences())

	f.setManners(t, true, false)
	_, err = f.send("hello")
	require.NoError(t, err)
	_, err = f.send("again")
	require.NoError(t, err)
	require.Equal(t, []string{
		"send " + groupID + " no typing",
		"presence available", "typing " + groupID, "send " + groupID + " hello",
		"typing " + groupID, "send " + groupID + " again",
	}, f.inst.Trace())

	f.clock.Advance(connectors.PresenceIdle)
	presence.Sweep(context.Background())
	require.Equal(t, []bool{true, false}, f.inst.Presences())
}

// TP-03b: set_presence reaches the account of a connection the AI operates; another AI is refused, and a
// platform without presence says so.
func TestSetPresenceThroughSends(t *testing.T) {
	f := newSendsFixture(t)
	ctx := context.Background()
	require.NoError(t, f.sends.SetPresence(ctx, f.atlas, f.conn, true))
	require.NoError(t, f.sends.SetPresence(ctx, f.atlas, f.conn, false))
	require.Equal(t, []bool{true, false}, f.inst.Presences())

	require.ErrorIs(t, f.sends.SetPresence(ctx, f.ai(t), f.conn, true), connectors.ErrNotOperator)
	require.ErrorIs(t, f.sends.SetPresence(ctx, f.atlas, "no-such-connection", true), access.ErrNotFound)

	conn, _, _ := f.plainConnection(t)
	err := f.sends.SetPresence(ctx, f.atlas, conn, true)
	var unsupported *connectors.UnsupportedError
	require.ErrorAs(t, err, &unsupported)
	require.Equal(t, "Fake has no presence to set", unsupported.Reason)
}
