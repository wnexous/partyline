package connectors_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/api/dto"
	"github.com/wnexous/partyline/internal/connectors"
	"github.com/wnexous/partyline/internal/platform"
)

// enqueueItem queues a message of the group for Atlas and returns it as the AI sees it.
func (f *sendsFixture) enqueueItem(t *testing.T, external, sender string, fromSelf bool, kind dto.MessageKind) platform.Event {
	t.Helper()
	ctx := context.Background()
	id, queued, err := f.queue.Enqueue(ctx, platform.Item{
		AgentID: f.atlas, ConnectorID: f.conn, ChatID: f.chat.ID, ExternalID: external, SenderID: sender,
		FromSelf: fromSelf, Kind: kind, Text: "synthetic",
	})
	require.NoError(t, err)
	require.True(t, queued)
	ev, err := f.queue.Get(ctx, f.atlas, id)
	require.NoError(t, err)
	return ev
}

func readItem(ev platform.Event) connectors.ReadItem {
	return connectors.ReadItem{ID: ev.ID, ExternalID: ev.ExternalID, SenderID: ev.SenderID, FromSelf: ev.FromSelf}
}

// TP-04a: mark_read sends one receipt for the chat with the platform ids and senders of the messages; the
// account's own messages and messages without a platform id are skipped.
func TestMarkReadSendsTheReceipt(t *testing.T) {
	f := newSendsFixture(t)
	ctx := context.Background()
	a := f.enqueueItem(t, "M1", senderID, false, "")
	b := f.enqueueItem(t, "M2", sender2, false, "")
	own := f.enqueueItem(t, "M3", "", true, "")
	noID := f.enqueueItem(t, "", sender2, false, "")
	n, err := f.sends.MarkRead(ctx, connectors.ReadInput{AgentID: f.atlas, ConnectorID: f.conn, ChatID: f.chat.ID,
		Items: []connectors.ReadItem{readItem(a), readItem(b), readItem(own), readItem(noID)}})
	require.NoError(t, err)
	require.Equal(t, 2, n)
	require.Equal(t, []connectors.ReadReceipt{{ChatID: groupID, Messages: []connectors.ReadMessage{
		{ID: "M1", SenderID: senderID}, {ID: "M2", SenderID: sender2},
	}}}, f.inst.Reads())

	n, err = f.sends.MarkRead(ctx, connectors.ReadInput{AgentID: f.atlas, ConnectorID: f.conn, ChatID: f.chat.ID,
		Items: []connectors.ReadItem{readItem(own)}})
	require.NoError(t, err)
	require.Zero(t, n, "nothing to mark")
	require.Len(t, f.inst.Reads(), 1, "no call for nothing")
}

// TP-04a: only the operator marks messages read, of a chat of the connection; a platform without read
// receipts says so.
func TestMarkReadRefusals(t *testing.T) {
	f := newSendsFixture(t)
	ctx := context.Background()
	a := f.enqueueItem(t, "M1", senderID, false, "")
	in := connectors.ReadInput{AgentID: f.ai(t), ConnectorID: f.conn, ChatID: f.chat.ID, Items: []connectors.ReadItem{readItem(a)}}
	_, err := f.sends.MarkRead(ctx, in)
	require.ErrorIs(t, err, connectors.ErrNotOperator)

	conn, chat, inst := f.plainConnection(t)
	in = connectors.ReadInput{AgentID: f.atlas, ConnectorID: conn, ChatID: f.chat.ID, Items: in.Items}
	_, err = f.sends.MarkRead(ctx, in)
	require.ErrorIs(t, err, connectors.ErrUnknownChat, "a chat of another connection")

	in.ChatID = chat.ID
	_, err = f.sends.MarkRead(ctx, in)
	var unsupported *connectors.UnsupportedError
	require.ErrorAs(t, err, &unsupported)
	require.Equal(t, "Fake has no read receipts", unsupported.Reason)
	require.Empty(t, inst.Reads())
}

// TP-04b: with read_receipts on, a reply marks the message it answers and the earlier messages of its chat
// that were not marked yet, newest first, never the account's own, a reaction or a later message; marked
// messages are not marked again. With the setting off nothing is marked.
func TestMarkReadThrough(t *testing.T) {
	f := newSendsFixture(t)
	ctx := context.Background()
	f.enqueueItem(t, "M1", senderID, false, "")
	f.enqueueItem(t, "R1", senderID, false, dto.MessageKindReaction)
	f.enqueueItem(t, "M2", "", true, "")
	answered := f.enqueueItem(t, "M3", sender2, false, "")
	f.enqueueItem(t, "M4", senderID, false, "") // came after the message answered

	f.sends.MarkReadThrough(ctx, f.atlas, f.conn, f.chat.ID, answered.Seq)
	require.Empty(t, f.inst.Reads(), "off by default")

	f.setManners(t, false, true)
	f.sends.MarkReadThrough(ctx, f.atlas, f.conn, f.chat.ID, answered.Seq)
	require.Equal(t, []connectors.ReadReceipt{{ChatID: groupID, Messages: []connectors.ReadMessage{
		{ID: "M3", SenderID: sender2}, {ID: "M1", SenderID: senderID},
	}}}, f.inst.Reads())

	f.sends.MarkReadThrough(ctx, f.atlas, f.conn, f.chat.ID, answered.Seq)
	require.Len(t, f.inst.Reads(), 1, "already marked")
}
