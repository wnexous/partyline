package whatsapp

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/connectors"
	"github.com/wnexous/partyline/internal/connectors/connectortest"
)

// receiptPayload is a Receipt event of evolution-go: the envelope carries the state, the data is
// whatsmeow's events.Receipt, whose chat may be the recipient's LID. Synthetic values.
func receiptPayload(t *testing.T, instance, state string, ids ...string) []byte {
	t.Helper()
	p, err := json.Marshal(map[string]any{
		"event": "Receipt", "instanceName": instance, "instanceId": "00000000-0000-0000-0000-000000000001",
		"instanceToken": "synthetic-instance-token",
		"state":         state,
		"data": map[string]any{
			"Chat": peerLID, "Sender": peerLID, "IsFromMe": true, "IsGroup": false,
			"MessageIDs": ids, "Timestamp": 1763990000, "Type": state,
		},
	})
	require.NoError(t, err)
	return p
}

// receiptFrame wraps a receipt payload in a broadcast frame.
func receiptFrame(t *testing.T, payload []byte) []byte {
	t.Helper()
	f, err := json.Marshal(Frame{Queue: "00000000-0000-0000-0000-000000000001.receipt", Payload: string(payload)})
	require.NoError(t, err)
	return f
}

// DS-01: the subscription the connection asks for always holds READ_RECEIPT beside the events the
// instance already had, MESSAGE and, only while the connection keeps its history, HISTORY_SYNC.
func TestDS01TheSubscriptionHoldsReadReceipt(t *testing.T) {
	require.Equal(t, []string{"MESSAGE", "READ_RECEIPT"}, wantedEvents("", false))
	require.Equal(t, []string{"MESSAGE", "READ_RECEIPT", "HISTORY_SYNC"}, wantedEvents("MESSAGE", true))
	require.Equal(t, []string{"MESSAGE", "CONNECTION", "READ_RECEIPT", "HISTORY_SYNC"},
		wantedEvents("MESSAGE,CONNECTION,HISTORY_SYNC", true))
	require.Equal(t, []string{"MESSAGE", "CONNECTION", "READ_RECEIPT"},
		wantedEvents("MESSAGE,CONNECTION,READ_RECEIPT", false), "READ_RECEIPT is not asked for twice")
	require.Equal(t, []string{"MESSAGE", "READ_RECEIPT"}, wantedEvents("ALL,HISTORY_SYNC", false))
}

// DS-02: a Receipt payload becomes the delivery receipt of each of its message ids: Delivered or Read;
// any other state, another event and a receipt of another instance are not delivery receipts.
func TestDS02ParseReceipt(t *testing.T) {
	rec, err := ParseReceipt(receiptPayload(t, testInstance, "Delivered", "M1", "", "M2"), testInstance)
	require.NoError(t, err)
	require.Equal(t, []string{"M1", "M2"}, rec.MessageIDs, "the ids the receipt names, never the chat")
	require.Equal(t, connectors.ReceiptDelivered, rec.State)

	rec, err = ParseReceipt(receiptPayload(t, testInstance, "Read", "M3"), testInstance)
	require.NoError(t, err)
	require.Equal(t, connectors.ReceiptRead, rec.State)

	for _, state := range []string{"", "ReadSelf", "Played", "Sender"} {
		_, err = ParseReceipt(receiptPayload(t, testInstance, state, "M1"), testInstance)
		require.ErrorIs(t, err, ErrNotReceipt, "state %q", state)
	}
	_, err = ParseReceipt(receiptPayload(t, "other", "Delivered", "M1"), testInstance)
	require.ErrorIs(t, err, ErrNotReceipt, "another instance's receipt")
	_, err = ParseReceipt(receiptPayload(t, testInstance, "Delivered"), testInstance)
	require.ErrorIs(t, err, ErrNotReceipt, "a receipt that names no message")
	_, err = ParseReceipt(frame(t, testInstance, dmInfo("M1"), `{"conversation":"hi"}`), testInstance)
	require.ErrorIs(t, err, ErrNotReceipt, "a message is no receipt")
	_, err = ParseReceipt([]byte("{"), testInstance)
	require.Error(t, err)
	require.False(t, errors.Is(err, ErrNotReceipt))
}

// DS-02, DS-06: the receipt frames of the connection's instance reach the handler as receipts, never as
// messages; another instance's receipt and a state that is no delivery receipt are ignored.
func TestDS02ReceiptFramesReachTheHandler(t *testing.T) {
	f := newFakeEvolution(t)
	c := newConnector(t, f)
	rec := connectortest.NewRecorder()
	sock := start(t, c, f, rec)

	push(t, sock, receiptFrame(t, receiptPayload(t, testInstance, "Delivered", "OUT1", "OUT2")))
	delivered := rec.NextReceipt(t)
	require.Equal(t, []string{"OUT1", "OUT2"}, delivered.MessageIDs)
	require.Equal(t, connectors.ReceiptDelivered, delivered.State)

	push(t, sock, receiptFrame(t, receiptPayload(t, testInstance, "Read", "OUT1")))
	require.Equal(t, connectors.ReceiptRead, rec.NextReceipt(t).State)

	push(t, sock, receiptFrame(t, receiptPayload(t, testInstance, "ReadSelf", "OUT1")))
	push(t, sock, receiptFrame(t, receiptPayload(t, "other", "Delivered", "OUT1")))
	push(t, sock, frame(t, testInstance, dmInfo("LIVE"), `{"conversation":"still a message"}`))
	require.Equal(t, "LIVE", rec.NextInbound(t).MessageID, "receipts are no inbound messages")
	require.True(t, rec.NoInbound())
	require.True(t, rec.NoReceipt())
}
