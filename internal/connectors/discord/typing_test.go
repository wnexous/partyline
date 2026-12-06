package discord

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/connectors"
)

// TP-01c: typing is triggered in the channel again every 8 s for the duration; a recording types too, and a
// refusal fails it.
func TestTypingTriggersTyping(t *testing.T) {
	f := newFakeSession()
	c := newWithSession(f, connectors.Deps{AllowPrivateNetworks: true, ID: "c1", UserAgent: "partyline/test"})
	var waited []time.Duration
	c.wait = func(_ context.Context, d time.Duration) error { waited = append(waited, d); return nil }

	require.NoError(t, c.Typing(context.Background(), connectors.Typing{ChatID: channelID, Duration: 6 * time.Second}))
	require.NoError(t, c.Typing(context.Background(), connectors.Typing{ChatID: channelID, Recording: true, Duration: connectors.RecordingTime}))
	require.Equal(t, []string{channelID, channelID}, f.typings)
	require.Equal(t, []time.Duration{6 * time.Second, 3 * time.Second}, waited)

	f.typingErr = errors.New("missing access")
	require.ErrorContains(t, c.Typing(context.Background(), connectors.Typing{ChatID: channelID, Duration: time.Second}), "typing")
}

// TP-03b, TP-04a: a bot has no presence a person reads in a chat, and Discord has no read receipts.
func TestDiscordHasNoPresenceOrReceipts(t *testing.T) {
	var c any = &Connector{}
	_, presence := c.(connectors.Presencer)
	_, receipts := c.(connectors.ReadMarker)
	require.False(t, presence)
	require.False(t, receipts)
}
