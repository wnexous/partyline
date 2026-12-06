package connectors_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/api/dto"
	"github.com/wnexous/partyline/internal/connectors"
	"github.com/wnexous/partyline/internal/connectors/connectortest"
	"github.com/wnexous/partyline/internal/store/db"
)

// setManners sets the connection's typing and read_receipts settings (TP-01b, TP-04b).
func (f *sendsFixture) setManners(t *testing.T, typing, receipts bool) {
	t.Helper()
	require.NoError(t, f.st.WithTx(context.Background(), func(q *db.Queries) error {
		return q.UpdateConnectorManners(context.Background(), db.UpdateConnectorMannersParams{
			Typing: typing, ReadReceipts: receipts, UpdatedAt: f.clock.Now().UnixMilli(), ID: f.conn,
		})
	}))
}

func typed(on bool) *bool { return &on }

// sendAsync sends in the background; the outcome arrives on the channel.
func (f *sendsFixture) sendAsync(in connectors.SendInput) <-chan connectors.SendInput {
	done := make(chan connectors.SendInput, 1)
	go func() {
		_, _ = f.sends.Send(context.Background(), in)
		done <- in
	}()
	return done
}

// waitQueued waits until n sends hold or wait for the chat's lane.
func (f *sendsFixture) waitQueued(t *testing.T, chatID string, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return connectors.QueuedSends(f.sends, chatID) == n },
		connectortest.Timeout, time.Millisecond, "%d sends in the lane", n)
}

// TP-01a: with the connection's typing on, a text is preceded by typing in its chat for 50 ms a character
// (at least 1 s, at most 6 s), and the text follows it.
func TestSendTypesBeforeTheText(t *testing.T) {
	f := newSendsFixture(t)
	f.setManners(t, true, false)
	for _, tc := range []struct {
		text string
		want time.Duration
	}{
		{"hello", time.Second},
		{strings.Repeat("a", 60), 3 * time.Second},
		{strings.Repeat("a", 300), 6 * time.Second},
	} {
		res, err := f.send(tc.text)
		require.NoError(t, err)
		require.Equal(t, dto.PlatformSendStatusSent, res.Status)
		got := f.inst.Typings()
		require.Equal(t, connectors.Typing{ChatID: groupID, Duration: tc.want}, got[len(got)-1])
	}
	require.Equal(t, []string{
		"typing " + groupID, "send " + groupID + " hello",
		"typing " + groupID, "send " + groupID + " " + strings.Repeat("a", 60),
		"typing " + groupID, "send " + groupID + " " + strings.Repeat("a", 300),
	}, f.inst.Trace())
}

// TP-01b: the setting is off by default and nothing types; the typing argument of a send overrides the
// setting either way, and a retry of the send follows what it chose.
func TestPerCallTypingOverridesTheSetting(t *testing.T) {
	f := newSendsFixture(t)
	_, err := f.send("plain")
	require.NoError(t, err)
	require.Empty(t, f.inst.Typings(), "off by default")

	in := f.input("asked to type")
	in.Typing = typed(true)
	_, err = f.sends.Send(context.Background(), in)
	require.NoError(t, err)
	require.Len(t, f.inst.Typings(), 1)

	f.setManners(t, true, false)
	in = f.input("asked not to")
	in.Typing = typed(false)
	res, err := f.sends.Send(context.Background(), in)
	require.NoError(t, err)
	require.Len(t, f.inst.Typings(), 1, "the call said no")
	require.False(t, f.sendRow(t, res.ID).Typing)
}

// TP-01a: a typing indicator the platform refuses is no failure: the message still goes out.
func TestTypingFailureStillSends(t *testing.T) {
	f := newSendsFixture(t)
	f.setManners(t, true, false)
	f.inst.SetTypingError(errors.New("presence refused"))
	res, err := f.send("still goes")
	require.NoError(t, err)
	require.Equal(t, dto.PlatformSendStatusSent, res.Status)
	require.Len(t, f.inst.Sent(), 1)
}

// plainConnection adds a connection of Atlas whose platform has none of the optional capabilities
// (reactions, typing, presence, read receipts), with a group chat.
func (f *sendsFixture) plainConnection(t *testing.T) (string, db.Chat, *connectortest.Instance) {
	t.Helper()
	f.fake.WithoutReactions()
	id := f.insertWithoutOperator(t, true)
	f.setOperator(t, id, f.atlas)
	f.m.Apply(id)
	inst := f.fake.Instance(t, id)
	inst.WaitRun(t)
	return id, f.newChat(t, id, groupID, "Team", "group"), inst
}

// TP-01c: a platform without typing shows nothing and the send does not wait for it.
func TestNoTypingOnAPlatformWithout(t *testing.T) {
	f := newSendsFixture(t)
	conn, chat, inst := f.plainConnection(t)
	res, err := f.sends.Send(context.Background(), connectors.SendInput{AgentID: f.atlas, ConnectorID: conn, ChatID: chat.ID, Text: "no typing here", Typing: typed(true)})
	require.NoError(t, err)
	require.Equal(t, dto.PlatformSendStatusSent, res.Status)
	require.Empty(t, inst.Typings())
	require.Len(t, inst.Sent(), 1)
}

// TP-01a: every attempt of a send that types types again, a retry included.
func TestRetryTypesAgain(t *testing.T) {
	f := newSendsFixture(t)
	f.setManners(t, true, false)
	f.inst.SetSendError(errors.New("platform down"))
	res, err := f.send("again")
	require.NoError(t, err)
	require.Equal(t, dto.PlatformSendStatusPending, res.Status)
	f.inst.SetSendError(nil)
	f.clock.Advance(time.Minute)
	require.NoError(t, f.sends.Flush(context.Background()))
	require.Equal(t, "sent", f.sendRow(t, res.ID).Status)
	require.Len(t, f.inst.Typings(), 2)
}

// TP-02a: messages to one chat go out one at a time in the order the AI sent them, each after its own
// typing: the second does not start typing before the first went out.
func TestSendsToOneChatGoInOrder(t *testing.T) {
	f := newSendsFixture(t)
	f.setManners(t, true, false)
	f.inst.HoldTyping()
	first := f.sendAsync(f.input("one"))
	f.inst.WaitTyping(t)
	second := f.sendAsync(f.input("two"))
	f.waitQueued(t, f.chat.ID, 2)
	require.Equal(t, []string{"typing " + groupID}, f.inst.Trace(), "the second waits for the first")
	f.inst.ReleaseTyping()
	<-first
	<-second
	require.Equal(t, []string{
		"typing " + groupID, "send " + groupID + " one",
		"typing " + groupID, "send " + groupID + " two",
	}, f.inst.Trace())
}

// TP-02a: a chat that types does not hold up a send to another chat.
func TestOtherChatsDoNotWait(t *testing.T) {
	f := newSendsFixture(t)
	f.setManners(t, true, false)
	other := f.newChat(t, f.conn, otherID, "Other group", "group")
	f.inst.HoldTyping()
	held := f.sendAsync(f.input("slow"))
	f.inst.WaitTyping(t)

	in := f.input("quick")
	in.ChatID, in.Typing = other.ID, typed(false)
	res, err := f.sends.Send(context.Background(), in)
	require.NoError(t, err)
	require.Equal(t, dto.PlatformSendStatusSent, res.Status, "sent while the other chat still types")
	f.inst.ReleaseTyping()
	<-held
	require.Equal(t, []string{"typing " + groupID, "send " + otherID + " quick", "send " + groupID + " slow"}, f.inst.Trace())
}

// TP-02c: a text that waits longer than QueueWait is answered queued, and goes out in order by itself.
func TestLongQueueAnswersQueued(t *testing.T) {
	f := newSendsFixture(t, func(d *connectors.SendsDeps) { d.QueueWait = 20 * time.Millisecond })
	f.setManners(t, true, false)
	f.inst.HoldTyping()
	res, err := f.send("takes a while")
	require.NoError(t, err)
	require.Equal(t, dto.PlatformSendResult{ID: res.ID, Status: dto.PlatformSendStatusQueued}, res)
	require.Equal(t, "sending", f.sendRow(t, res.ID).Status, "in flight, not a retry")
	next, err := f.send("after it")
	require.NoError(t, err)
	require.Equal(t, dto.PlatformSendStatusQueued, next.Status)

	f.inst.ReleaseTyping()
	require.Eventually(t, func() bool { return f.sendRow(t, next.ID).Status == "sent" }, connectortest.Timeout, time.Millisecond)
	require.Equal(t, "sent", f.sendRow(t, res.ID).Status)
	sent := f.inst.Sent()
	require.Equal(t, []string{"takes a while", "after it"}, []string{sent[0].Text, sent[1].Text})
}

// TP-02b: a send to a chat whose earlier send waits for a retry does not overtake it: it waits as pending
// behind it, without using an attempt, and the worker sends both in order.
func TestSendWaitsBehindAPendingOne(t *testing.T) {
	f := newSendsFixture(t)
	f.inst.SetSendError(errors.New("platform down"))
	first, err := f.send("first")
	require.NoError(t, err)
	require.Equal(t, dto.PlatformSendStatusPending, first.Status)
	f.inst.SetSendError(nil)

	second, err := f.send("second")
	require.NoError(t, err)
	require.Equal(t, dto.PlatformSendStatusPending, second.Status)
	require.Contains(t, second.Error, "earlier message to this chat")
	require.Empty(t, f.inst.Sent(), "nothing overtook the first")
	row := f.sendRow(t, second.ID)
	require.Equal(t, int64(0), row.Attempts)
	require.Equal(t, "second", row.Text, "kept for the worker")

	require.NoError(t, f.sends.Flush(context.Background()))
	require.Empty(t, f.inst.Sent(), "the first is not due yet, so neither goes")
	f.clock.Advance(time.Minute)
	require.NoError(t, f.sends.Flush(context.Background()))
	sent := f.inst.Sent()
	require.Len(t, sent, 2)
	require.Equal(t, []string{"first", "second"}, []string{sent[0].Text, sent[1].Text})
}

// TP-02b: a file behind an earlier send that waits for a retry fails at once with why: a file is not kept,
// so it cannot wait.
func TestFileBehindAPendingSendFails(t *testing.T) {
	f := newSendsFixture(t)
	f.inst.SetSendError(errors.New("platform down"))
	_, err := f.send("first")
	require.NoError(t, err)
	f.inst.SetSendError(nil)

	in := f.input("")
	in.File = connectors.BytesFile("report.pdf", "application/pdf", []byte("synthetic report"))
	res, err := f.sends.Send(context.Background(), in)
	require.NoError(t, err)
	require.Equal(t, dto.PlatformSendStatusFailed, res.Status)
	require.Contains(t, res.Error, "send it again")
	require.Empty(t, f.inst.Sent())
}

// TP-02b: the worker retries the sends of different chats at the same time, so a chat that types does not
// hold up another, and the sends of each chat in order.
func TestFlushRetriesChatsInOrder(t *testing.T) {
	f := newSendsFixture(t)
	other := f.newChat(t, f.conn, otherID, "Other group", "group")
	f.inst.SetSendError(errors.New("platform down"))
	for _, text := range []string{"a1", "a2"} {
		in := f.input(text)
		in.Typing = typed(true)
		_, err := f.sends.Send(context.Background(), in)
		require.NoError(t, err)
	}
	f.inst.WaitTyping(t) // the first attempt of a1 typed; a2 waits behind it without an attempt
	for _, text := range []string{"b1", "b2"} {
		in := f.input(text)
		in.ChatID = other.ID
		_, err := f.sends.Send(context.Background(), in)
		require.NoError(t, err)
	}
	f.inst.SetSendError(nil)
	f.clock.Advance(time.Minute)
	before := len(f.inst.Trace())
	f.inst.HoldTyping()
	flushed := make(chan error, 1)
	go func() { flushed <- f.sends.Flush(context.Background()) }()
	f.inst.WaitTyping(t) // the retry of a1 types
	require.Equal(t, "b1", f.inst.WaitSend(t).Text, "chat b goes while chat a types")
	require.Equal(t, "b2", f.inst.WaitSend(t).Text)
	f.inst.ReleaseTyping()
	require.NoError(t, <-flushed)

	var a []string
	for _, e := range f.inst.Trace()[before:] {
		if strings.HasPrefix(e, "send "+groupID) {
			a = append(a, strings.TrimPrefix(e, "send "+groupID+" "))
		}
	}
	require.Equal(t, []string{"a1", "a2"}, a)
}
