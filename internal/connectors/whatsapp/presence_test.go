package whatsapp

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/connectors"
)

// TP-01c: typing goes to POST /message/presence with the instance token: composing for the duration in
// milliseconds (evolution-go marks the account available, keeps the indicator up for the delay and sends
// paused before it answers), "recording" as isAudio; a chat of another instance is refused.
func TestTypingCallsChatPresence(t *testing.T) {
	f := newFakeEvolution(t)
	c := newConnector(t, f)
	ctx := context.Background()
	require.NoError(t, c.Typing(ctx, connectors.Typing{ChatID: ChatID(testInstance, peerJID), Duration: 2500 * time.Millisecond}))
	req := f.next("/message/presence")
	require.Equal(t, []string{http.MethodPost, acmeToken}, []string{req.Method, req.APIKey})
	require.Equal(t, map[string]any{"number": peerJID, "state": "composing", "isAudio": false, "delay": float64(2500)}, req.Body)

	require.NoError(t, c.Typing(ctx, connectors.Typing{ChatID: ChatID(testInstance, groupJID), Recording: true, Duration: connectors.RecordingTime}))
	require.Equal(t, map[string]any{"number": groupJID, "state": "composing", "isAudio": true, "delay": float64(3000)}, f.next("/message/presence").Body)

	require.ErrorIs(t, c.Typing(ctx, connectors.Typing{ChatID: ChatID("other", peerJID), Duration: time.Second}), ErrOtherInstance)
	require.Equal(t, 2, f.count("/message/presence"))
}

// TP-01c: the message that follows typing goes without the delay of /send/text, which would show nothing on
// an account evolution-go keeps unavailable.
func TestTextAfterTypingHasNoDelay(t *testing.T) {
	f := newFakeEvolution(t)
	c := newConnector(t, f)
	_, err := c.Send(context.Background(), connectors.Outbound{ChatID: ChatID(testInstance, peerJID), Text: "oi", Unsigned: true})
	require.NoError(t, err)
	require.NotContains(t, f.next("/send/text").Body, "delay")
}

// TP-03: available is the side effect of /message/presence, sent as paused to the account's own number (no
// device suffix), which shows nothing to anyone; unavailable is unsupported and calls nothing.
func TestSetPresence(t *testing.T) {
	f := newFakeEvolution(t)
	c := newConnector(t, f)
	ctx := context.Background()
	require.NoError(t, c.SetPresence(ctx, true))
	req := f.next("/message/presence")
	require.Equal(t, acmeToken, req.APIKey)
	require.Equal(t, map[string]any{"number": "5511999990000@s.whatsapp.net", "state": "paused"}, req.Body)

	err := c.SetPresence(ctx, false)
	var unsupported *connectors.UnsupportedError
	require.ErrorAs(t, err, &unsupported)
	require.Contains(t, unsupported.Reason, "no call that marks the WhatsApp account unavailable")
	require.Contains(t, unsupported.Reason, "push notifications")
	require.Equal(t, 1, f.count("/message/presence"))
}

// TP-03: an instance that does not report its number cannot be marked available.
func TestSetPresenceWithoutTheNumber(t *testing.T) {
	f := newFakeEvolution(t)
	f.setConnected(testInstance, false)
	f.mu.Lock()
	for _, inst := range f.instances {
		if inst["name"] == testInstance {
			delete(inst, "jid")
		}
	}
	f.mu.Unlock()
	c := newConnector(t, f)
	require.ErrorContains(t, c.SetPresence(context.Background(), true), "which number")
	require.Zero(t, f.count("/message/presence"))
}

// TP-04a: a direct chat's messages are marked read with POST /message/markread, all their ids at once and
// the chat as number; a group is unsupported (evolution-go names the chat as the sender) and calls nothing.
func TestMarkReadInADirectChat(t *testing.T) {
	f := newFakeEvolution(t)
	c := newConnector(t, f)
	ctx := context.Background()
	require.NoError(t, c.MarkRead(ctx, connectors.ReadReceipt{ChatID: ChatID(testInstance, peerJID), Messages: []connectors.ReadMessage{
		{ID: "M1", SenderID: peerJID}, {ID: "M2", SenderID: peerJID},
	}}))
	req := f.next("/message/markread")
	require.Equal(t, acmeToken, req.APIKey)
	require.Equal(t, map[string]any{"id": []any{"M1", "M2"}, "number": peerJID}, req.Body)

	err := c.MarkRead(ctx, connectors.ReadReceipt{ChatID: ChatID(testInstance, groupJID), Messages: []connectors.ReadMessage{{ID: "G1", SenderID: peerJID}}})
	var unsupported *connectors.UnsupportedError
	require.ErrorAs(t, err, &unsupported)
	require.Contains(t, unsupported.Reason, "direct chats only")
	require.Equal(t, 1, f.count("/message/markread"))
}

// TP-04a: a refusal of evolution-go fails the receipt without the token in the error.
func TestMarkReadFailure(t *testing.T) {
	f := newFakeEvolution(t)
	f.sendErr = http.StatusInternalServerError
	c := newConnector(t, f)
	err := c.MarkRead(context.Background(), connectors.ReadReceipt{ChatID: ChatID(testInstance, peerJID), Messages: []connectors.ReadMessage{{ID: "M1"}}})
	require.ErrorContains(t, err, "500")
	require.NotContains(t, err.Error(), acmeToken)
}
