package telegram

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/connectors"
)

// TP-01c: typing sends sendChatAction "typing" again every 4 s for the duration, and "record_voice" before an
// audio; a refusal fails it without the token.
func TestTypingSendsChatActions(t *testing.T) {
	f := newFakeBotAPI(t)
	c := newConnector(t, f)
	var waited []time.Duration
	c.wait = func(_ context.Context, d time.Duration) error { waited = append(waited, d); return nil }
	ctx := context.Background()

	require.NoError(t, c.Typing(ctx, connectors.Typing{ChatID: strconv.Itoa(groupChat), Duration: 6 * time.Second}))
	for range 2 {
		require.Equal(t, map[string]any{"chat_id": float64(groupChat), "action": "typing"}, f.next("sendChatAction").JSON)
	}
	require.Equal(t, []time.Duration{4 * time.Second, 2 * time.Second}, waited)

	require.NoError(t, c.Typing(ctx, connectors.Typing{ChatID: strconv.Itoa(groupChat), Recording: true, Duration: connectors.RecordingTime}))
	require.Equal(t, map[string]any{"chat_id": float64(groupChat), "action": "record_voice"}, f.next("sendChatAction").JSON)

	f.fail("sendChatAction", http.StatusBadRequest)
	err := c.Typing(ctx, connectors.Typing{ChatID: strconv.Itoa(groupChat), Duration: time.Second})
	require.Error(t, err)
	require.NotContains(t, err.Error(), botToken)
}

// TP-03b, TP-04a: a bot has neither presence nor read receipts.
func TestTelegramHasNoPresenceOrReceipts(t *testing.T) {
	var c any = &Connector{}
	_, presence := c.(connectors.Presencer)
	_, receipts := c.(connectors.ReadMarker)
	require.False(t, presence)
	require.False(t, receipts)
}
