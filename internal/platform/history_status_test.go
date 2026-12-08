package platform_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/api/dto"
	"github.com/wnexous/partyline/internal/platform"
	"github.com/wnexous/partyline/internal/store/db"
)

// newHistory returns a chat history on the fixture's store and clock, keeping forever both the WhatsApp
// and the Telegram connection.
func (f *fixture) newHistory(t *testing.T) *platform.History {
	t.Helper()
	ctx := context.Background()
	for _, id := range []string{f.wa, f.tg} {
		require.NoError(t, f.st.WithTx(ctx, func(q *db.Queries) error {
			return q.SetConnectorHistoryDays(ctx, db.SetConnectorHistoryDaysParams{
				HistoryDays: platform.HistoryForever, UpdatedAt: f.clock.Now().UnixMilli(), ID: id,
			})
		}))
	}
	return platform.NewHistory(platform.HistoryDeps{Store: f.st, Now: f.clock.Now})
}

// sent keeps a message the account itself sent through the connection in the chat.
func (f *fixture) keptSent(t *testing.T, h *platform.History, connectorID, chatID, external string, status dto.DeliveryStatus) {
	t.Helper()
	kept, err := h.Record(context.Background(), platform.HistoryMessage{
		ConnectorID: connectorID, ChatID: chatID, ExternalID: external, FromSelf: true, Text: "hello " + external,
		Status: status, At: t0,
	})
	require.NoError(t, err)
	require.True(t, kept)
}

// received keeps a message of somebody else in the chat.
func (f *fixture) keptReceived(t *testing.T, h *platform.History, connectorID, chatID, external string) {
	t.Helper()
	kept, err := h.Record(context.Background(), platform.HistoryMessage{
		ConnectorID: connectorID, ChatID: chatID, ExternalID: external, SenderID: "5511999990000", Text: "hi", At: t0,
	})
	require.NoError(t, err)
	require.True(t, kept)
}

// statuses reads the chat's history and returns its statuses by platform message id.
func (f *fixture) statuses(t *testing.T, h *platform.History, chatID string) map[string]dto.DeliveryStatus {
	t.Helper()
	entries, _, err := h.Page(context.Background(), chatID, time.Time{}, "", platform.HistoryPageMax)
	require.NoError(t, err)
	out := make(map[string]dto.DeliveryStatus, len(entries))
	for _, e := range entries {
		out[e.ExternalID] = e.Status
	}
	return out
}

// DS-03: a status only moves forward. sent becomes delivered, delivered becomes read, and a late
// Delivered never takes a read back; a status the message already has changes nothing.
func TestDS03StatusNeverGoesBack(t *testing.T) {
	f := newFixture(t)
	h := f.newHistory(t)
	ctx := context.Background()
	f.keptSent(t, h, f.wa, f.waGroup, "OUT1", dto.DeliveryStatusSent)
	require.Equal(t, dto.DeliveryStatusSent, f.statuses(t, h, f.waGroup)["OUT1"])

	changed, err := h.SetStatus(ctx, f.wa, "OUT1", dto.DeliveryStatusDelivered)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, dto.DeliveryStatusDelivered, f.statuses(t, h, f.waGroup)["OUT1"])

	changed, err = h.SetStatus(ctx, f.wa, "OUT1", dto.DeliveryStatusRead)
	require.NoError(t, err)
	require.True(t, changed)

	for _, late := range []dto.DeliveryStatus{dto.DeliveryStatusDelivered, dto.DeliveryStatusSent} {
		changed, err = h.SetStatus(ctx, f.wa, "OUT1", late)
		require.NoError(t, err)
		require.False(t, changed, "a late %s changes nothing", late)
		require.Equal(t, dto.DeliveryStatusRead, f.statuses(t, h, f.waGroup)["OUT1"])
	}
	changed, err = h.SetStatus(ctx, f.wa, "OUT1", dto.DeliveryStatusRead)
	require.NoError(t, err)
	require.False(t, changed, "the status it already has changes nothing")
}

// DS-03: a receipt is matched by the connection and the platform message id, never by chat; a message of
// another sender and one the history does not have take no status.
func TestDS03StatusIsMatchedByConnectionAndMessageID(t *testing.T) {
	f := newFixture(t)
	h := f.newHistory(t)
	ctx := context.Background()
	f.keptSent(t, h, f.wa, f.waGroup, "SAME", dto.DeliveryStatusSent)
	f.keptSent(t, h, f.tg, f.tgDM, "SAME", dto.DeliveryStatusSent)
	f.keptReceived(t, h, f.wa, f.waGroup, "IN1")

	changed, err := h.SetStatus(ctx, f.wa, "SAME", dto.DeliveryStatusDelivered)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, dto.DeliveryStatusDelivered, f.statuses(t, h, f.waGroup)["SAME"], "the WhatsApp message")
	require.Equal(t, dto.DeliveryStatusSent, f.statuses(t, h, f.tgDM)["SAME"], "the other connection's message with the same id")

	changed, err = h.SetStatus(ctx, f.tg, "SAME", dto.DeliveryStatusRead)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, dto.DeliveryStatusRead, f.statuses(t, h, f.tgDM)["SAME"])

	changed, err = h.SetStatus(ctx, f.wa, "IN1", dto.DeliveryStatusRead)
	require.NoError(t, err)
	require.False(t, changed, "a message of another sender has no status")
	require.Empty(t, f.statuses(t, h, f.waGroup)["IN1"])

	changed, err = h.SetStatus(ctx, f.wa, "UNKNOWN", dto.DeliveryStatusRead)
	require.NoError(t, err)
	require.False(t, changed, "a message the history does not have")
}
