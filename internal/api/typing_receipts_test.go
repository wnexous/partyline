package api_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/api/dto"
	"github.com/wnexous/partyline/internal/connectors"
	"github.com/wnexous/partyline/internal/platform"
	"github.com/wnexous/partyline/internal/testkit"
)

func on(b bool) *bool { return &b }

// patchManners changes the connection's typing and read_receipts settings as alice, an admin of its
// organization.
func (f *replyFixture) patchManners(t *testing.T, req dto.UpdateConnectorRequest) dto.Connector {
	t.Helper()
	return testkit.Decode[dto.Connector](f.alice.Patch("/api/v1/connectors/"+f.conn.ID, req).RequireStatus(http.StatusOK))
}

// TP-01b, TP-04b: a connection neither types nor marks messages read until an admin turns it on; each
// setting is read back and changes alone.
func TestTypingSettingsDefaultOffAndPatch(t *testing.T) {
	f := newReplyFixture(t)
	got := testkit.Decode[dto.Connector](f.alice.Get("/api/v1/connectors/" + f.conn.ID).RequireStatus(http.StatusOK))
	require.False(t, got.Typing)
	require.False(t, got.ReadReceipts)

	got = f.patchManners(t, dto.UpdateConnectorRequest{Typing: on(true)})
	require.Equal(t, []bool{true, false}, []bool{got.Typing, got.ReadReceipts})
	got = f.patchManners(t, dto.UpdateConnectorRequest{ReadReceipts: on(true)})
	require.Equal(t, []bool{true, true}, []bool{got.Typing, got.ReadReceipts})
	got = f.patchManners(t, dto.UpdateConnectorRequest{Typing: on(false)})
	require.Equal(t, []bool{false, true}, []bool{got.Typing, got.ReadReceipts})
	list := testkit.Decode[dto.List[dto.Connector]](f.alice.Get("/api/v1/connectors").RequireStatus(http.StatusOK)).Items
	require.Equal(t, []bool{false, true}, []bool{list[0].Typing, list[0].ReadReceipts})
}

// TP-01b: the typing argument of a send and of a reply overrides the connection's setting.
func TestSendTypingArgument(t *testing.T) {
	f := newReplyFixture(t)
	as := f.token.AsAgent("Atlas")
	as.Post(connectionChatPath(f.conn.ID, f.group.ID), dto.SendToChatRequest{Text: "typed", Typing: on(true)}).RequireStatus(http.StatusCreated)
	require.Equal(t, []connectors.Typing{{ChatID: "120363000000000001@g.us", Duration: connectors.MinTyping}}, f.inst.Typings())

	f.patchManners(t, dto.UpdateConnectorRequest{Typing: on(true)})
	as.Post(connectionChatPath(f.conn.ID, f.group.ID), dto.SendToChatRequest{Text: "not typed", Typing: on(false)}).RequireStatus(http.StatusCreated)
	require.Len(t, f.inst.Typings(), 1)
	as.Post(connectionChatPath(f.conn.ID, f.group.ID), dto.SendToChatRequest{Text: "the setting types"}).RequireStatus(http.StatusCreated)
	require.Len(t, f.inst.Typings(), 2)

	asked := f.enqueue(t, f.atlas, f.dm, "M1", "oi")
	as.Post(replyPath+asked+"/reply", dto.ReplyRequest{Text: "no typing", Typing: on(false)}).RequireStatus(http.StatusCreated)
	require.Len(t, f.inst.Typings(), 2)
	as.Post(replyPath+asked+"/reply", dto.ReplyRequest{Text: "typing"}).RequireStatus(http.StatusCreated)
	require.Len(t, f.inst.Typings(), 3)
}

// TP-04b: with read_receipts on, a reply first marks the message it answers and the earlier unread ones of
// its chat read, then the answer goes out; with it off a reply marks nothing.
func TestReplyMarksReadWhenOn(t *testing.T) {
	f := newReplyFixture(t)
	first := f.enqueue(t, f.atlas, f.dm, "M1", "oi")
	f.reply("Atlas", first, "olá").RequireStatus(http.StatusCreated)
	require.Empty(t, f.inst.Reads(), "off by default")

	f.patchManners(t, dto.UpdateConnectorRequest{ReadReceipts: on(true)})
	f.enqueue(t, f.atlas, f.dm, "M2", "are you there?")
	third := f.enqueue(t, f.atlas, f.dm, "M3", "hello?")
	f.reply("Atlas", third, "yes").RequireStatus(http.StatusCreated)
	require.Equal(t, []connectors.ReadReceipt{{ChatID: "5511999990000", Messages: []connectors.ReadMessage{
		{ID: "M3", SenderID: "5511999990000"}, {ID: "M2", SenderID: "5511999990000"}, {ID: "M1", SenderID: "5511999990000"},
	}}}, f.inst.Reads())
	trace := f.inst.Trace()
	require.Equal(t, []string{"read 5511999990000", "send 5511999990000 yes"}, trace[len(trace)-2:], "the ticks come before the answer")

	f.inst.SetReadError(errors.New("platform down"))
	fourth := f.enqueue(t, f.atlas, f.dm, "M4", "thanks")
	f.reply("Atlas", fourth, "you're welcome").RequireStatus(http.StatusCreated) // a receipt that fails stops no reply
}

const markReadPath = "/api/v1/agent/messages/read"

// TP-04a: mark_read marks messages of one chat of the AI's connection read and says how many; the account's
// own messages are skipped. Messages of two chats are 422, an unknown message or another AI's 404, and no
// message or too many 422.
func TestMarkReadEndpoint(t *testing.T) {
	f := newReplyFixture(t)
	as := f.token.AsAgent("Atlas")
	a := f.enqueue(t, f.atlas, f.dm, "M1", "oi")
	b := f.enqueue(t, f.atlas, f.dm, "M2", "tudo bem?")
	own := f.enqueue(t, f.atlas, f.dm, "M3", "typed on the phone", func(it *platform.Item) { it.FromSelf = true })
	got := testkit.Decode[dto.MarkPlatformReadResult](as.Post(markReadPath, dto.MarkPlatformReadRequest{MessageIDs: []string{a, b, own}}).RequireStatus(http.StatusOK))
	require.Equal(t, 2, got.Marked)
	require.Equal(t, []connectors.ReadReceipt{{ChatID: "5511999990000", Messages: []connectors.ReadMessage{
		{ID: "M1", SenderID: "5511999990000"}, {ID: "M2", SenderID: "5511999990000"},
	}}}, f.inst.Reads())

	group := f.enqueue(t, f.atlas, f.group, "G1", "team")
	as.Post(markReadPath, dto.MarkPlatformReadRequest{MessageIDs: []string{a, group}}).RequireError(http.StatusUnprocessableEntity, dto.ErrorCodeInvalid)
	as.Post(markReadPath, dto.MarkPlatformReadRequest{MessageIDs: []string{"no-such-message"}}).RequireError(http.StatusNotFound, dto.ErrorCodeNotFound)
	f.token.AsAgent("Notes").Post(markReadPath, dto.MarkPlatformReadRequest{MessageIDs: []string{a}}).RequireError(http.StatusNotFound, dto.ErrorCodeNotFound)
	as.Post(markReadPath, dto.MarkPlatformReadRequest{}).RequireError(http.StatusUnprocessableEntity, dto.ErrorCodeInvalid)
	many := make([]string, connectors.MaxMarkRead+1)
	for i := range many {
		many[i] = a
	}
	as.Post(markReadPath, dto.MarkPlatformReadRequest{MessageIDs: many}).RequireError(http.StatusUnprocessableEntity, dto.ErrorCodeInvalid)
	require.Len(t, f.inst.Reads(), 1)

	f.inst.SetReadError(&connectors.UnsupportedError{Reason: "read receipts in direct chats only"})
	res := as.Post(markReadPath, dto.MarkPlatformReadRequest{MessageIDs: []string{group}}).RequireError(http.StatusUnprocessableEntity, dto.ErrorCodeUnsupported)
	require.Contains(t, res.Message, "direct chats only")
}

// TP-03b: set_presence sets the account's presence and says when an available account falls back; a state
// that is neither is 422, a platform that cannot is 422 unsupported with why, and only the operator may.
func TestSetPresenceEndpoint(t *testing.T) {
	f := newReplyFixture(t)
	path := "/api/v1/agent/connections/" + f.conn.ID + "/presence"
	as := f.token.AsAgent("Atlas")
	got := testkit.Decode[dto.SetPresenceResult](as.Post(path, dto.SetPresenceRequest{State: dto.PresenceAvailable}).RequireStatus(http.StatusOK))
	require.Equal(t, dto.SetPresenceResult{State: dto.PresenceAvailable, FallbackSeconds: 180}, got)
	got = testkit.Decode[dto.SetPresenceResult](as.Post(path, dto.SetPresenceRequest{State: dto.PresenceUnavailable}).RequireStatus(http.StatusOK))
	require.Equal(t, dto.SetPresenceResult{State: dto.PresenceUnavailable}, got)
	require.Equal(t, []bool{true, false}, f.inst.Presences())

	as.Post(path, dto.SetPresenceRequest{State: "away"}).RequireError(http.StatusUnprocessableEntity, dto.ErrorCodeInvalid)
	f.token.AsAgent("Notes").Post(path, dto.SetPresenceRequest{State: dto.PresenceAvailable}).RequireError(http.StatusForbidden, dto.ErrorCodeNotOperator)

	f.inst.SetPresenceError(&connectors.UnsupportedError{Reason: "evolution-go has no call that marks the account unavailable"})
	res := as.Post(path, dto.SetPresenceRequest{State: dto.PresenceUnavailable}).RequireError(http.StatusUnprocessableEntity, dto.ErrorCodeUnsupported)
	require.Contains(t, res.Message, "evolution-go has no call")
}
