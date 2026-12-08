package connectors_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/api/dto"
	"github.com/wnexous/partyline/internal/connectors"
	"github.com/wnexous/partyline/internal/connectors/connectortest"
	"github.com/wnexous/partyline/internal/testkit"
)

// receiptsKind makes the fake connection's platform report what became of the messages the account sent
// (DS-02).
func receiptsKind(kind *connectors.Kind) { kind.CanReceipts = true }

// receiptsEnv is an inbound environment whose platform reports delivery receipts.
func receiptsEnv(t *testing.T, opts ...testkit.Option) *inboundEnv {
	t.Helper()
	return newInboundEnvKind(t, receiptsKind, opts...)
}

// statusesByText reads the history of the chat and returns the status of each message by its text.
func statusesByText(h dto.ChatHistory) map[string]dto.DeliveryStatus {
	out := make(map[string]dto.DeliveryStatus, len(h.Messages))
	for _, m := range h.Messages {
		out[m.Text] = m.Status
	}
	return out
}

// receiptOf tells the connection what the platform says became of the messages.
func (e *inboundEnv) receiptOf(t *testing.T, state connectors.ReceiptState, ids ...string) {
	t.Helper()
	e.inst.Receipt(context.Background(), connectors.Receipt{MessageIDs: ids, State: state})
}

// DS-03: a message the AI sent through a connection that keeps its history starts as sent; a receipt of
// the platform makes it delivered and then read, and a late delivered never takes the read back. What the
// account typed on the phone takes the receipts too; a message of another sender has no status.
func TestDS03SentMessagesTakeTheReceipts(t *testing.T) {
	e := receiptsEnv(t)
	e.keep(t, 30)
	chat := e.dmChat(t, dmA)
	send := e.connectionSend(t, chat, "on its way")
	e.inst.WaitSend(t)
	e.emit(ownDM(dmA, "TYPED", "typed on the phone"))

	h := e.history(t, chat)
	require.Equal(t, map[string]dto.DeliveryStatus{
		"oi": "", "on its way": dto.DeliveryStatusSent, "typed on the phone": "",
	}, statusesByText(h), "the AI's send starts as sent; what people wrote has no status")
	require.Equal(t, send.ID, h.Messages[1].MessageID, "the send is kept under its id")
	require.Equal(t, dto.DeliveryStatusSent, h.Messages[1].Status)

	e.receiptOf(t, connectors.ReceiptRead, "ext-1")
	require.Equal(t, dto.DeliveryStatusRead, statusesByText(e.history(t, chat))["on its way"])

	e.receiptOf(t, connectors.ReceiptDelivered, "ext-1")
	require.Equal(t, dto.DeliveryStatusRead, statusesByText(e.history(t, chat))["on its way"], "a late delivered leaves the read")

	// What the account typed on the phone takes a receipt as well.
	require.Empty(t, statusesByText(e.history(t, chat))["typed on the phone"])
	e.receiptOf(t, connectors.ReceiptDelivered, "TYPED")
	require.Equal(t, dto.DeliveryStatusDelivered, statusesByText(e.history(t, chat))["typed on the phone"])

	// A message of another sender never gets one, whatever id a receipt names.
	e.receiptOf(t, connectors.ReceiptRead, h.Messages[0].MessageID)
	require.Empty(t, statusesByText(e.history(t, chat))["oi"])
}

// DS-03: a file sent with its caption is one kept message; a receipt of a later message the send created
// (here a part of the text) names it too.
func TestDS03AFileAndALaterPartNameTheSend(t *testing.T) {
	e := receiptsEnv(t)
	e.keep(t, 30)
	chat := e.dmChat(t, dmA)
	_, err := e.env.App.Sends.Send(context.Background(), connectors.SendInput{
		AgentID: e.operator, ConnectorID: e.conn.ID, ChatID: chat, Text: "the report", File: reportFile(),
	})
	require.NoError(t, err)
	e.inst.WaitSend(t)
	require.Equal(t, dto.DeliveryStatusSent, statusesByText(e.history(t, chat))["the report"])

	e.inst.SetSendParts(2)
	_, err = e.env.App.Sends.Send(context.Background(), connectors.SendInput{
		AgentID: e.operator, ConnectorID: e.conn.ID, ChatID: chat, Text: "a long answer",
	})
	require.NoError(t, err)
	e.inst.WaitSend(t)

	e.receiptOf(t, connectors.ReceiptDelivered, "ext-2.p1")
	require.Equal(t, dto.DeliveryStatusDelivered, statusesByText(e.history(t, chat))["a long answer"],
		"a later message of the send names it")
}

// DS-04: the API history carries the status of each message that has one and no field at all for the
// others; a platform that reports no receipts leaves every message without a status.
func TestDS04TheHistoryCarriesTheStatus(t *testing.T) {
	e := receiptsEnv(t)
	e.keep(t, 30)
	chat := e.dmChat(t, dmA)
	e.connectionSend(t, chat, "on its way")
	e.inst.WaitSend(t)
	e.receiptOf(t, connectors.ReceiptDelivered, "ext-1")

	res := e.alice.Get("/api/v1/connectors/" + e.conn.ID + "/chats/" + url.PathEscape(chat) + "/history").RequireStatus(http.StatusOK)
	require.Contains(t, string(res.Body), `"status":"delivered"`)
	require.NotContains(t, string(res.Body), `"status":""`, "a message without a status carries no field")

	plain := newInboundEnv(t) // a platform without receipts
	plain.keep(t, 30)
	plainChat := plain.dmChat(t, dmA)
	plain.connectionSend(t, plainChat, "on its way")
	plain.inst.WaitSend(t)
	require.Empty(t, statusesByText(plain.history(t, plainChat))["on its way"],
		"Telegram, Discord and webhooks have no receipts, so no status")
}

// DS-06: a receipt changes the kept status and nothing else: it is no message, opens no room and leaves
// the AI's queue and unread counts as they were.
func TestDS06ReceiptsAreNotMessages(t *testing.T) {
	e := receiptsEnv(t)
	e.keep(t, 30)
	chat := e.dmChat(t, dmA)
	e.connectionSend(t, chat, "on its way")
	e.inst.WaitSend(t)
	before := struct {
		rooms, messages, items, queued int
	}{
		rooms: e.count(t, `SELECT COUNT(*) FROM rooms`), messages: e.count(t, `SELECT COUNT(*) FROM messages`),
		items: e.count(t, `SELECT COUNT(*) FROM platform_items`), queued: len(e.queued(t)),
	}

	e.receiptOf(t, connectors.ReceiptDelivered, "ext-1")
	e.receiptOf(t, connectors.ReceiptRead, "ext-1")

	require.Equal(t, dto.DeliveryStatusRead, statusesByText(e.history(t, chat))["on its way"])
	require.Equal(t, before.rooms, e.count(t, `SELECT COUNT(*) FROM rooms`), "no room")
	require.Equal(t, before.messages, e.count(t, `SELECT COUNT(*) FROM messages`), "no message")
	require.Equal(t, before.items, e.count(t, `SELECT COUNT(*) FROM platform_items`), "nothing queued")
	require.Len(t, e.queued(t), before.queued, "nothing delivered")
}

// notifier records the notices a Receipts would send (DS-05) instead of handing them to a live session.
type notifier struct {
	mu     sync.Mutex
	agents []string
	texts  []string
}

func (n *notifier) notify(agentID, text string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.agents = append(n.agents, agentID)
	n.texts = append(n.texts, text)
	return true
}

func (n *notifier) list() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.texts...)
}

// watching is the Receipts under test, on the environment's store and the same fake clock. A platform
// that reports receipts watches; one that does not reports nothing to watch (DS-02).
func (e *inboundEnv) watching(t *testing.T, clock *testkit.Clock, n *notifier, receipts bool) *connectors.Receipts {
	t.Helper()
	kind := connectortest.New().Kind()
	kind.CanReceipts = receipts
	return connectors.NewReceipts(connectors.ReceiptsDeps{
		Store: e.env.App.Store, History: e.env.App.History, Kinds: connectors.NewRegistry(kind), Notify: n.notify,
		Now: clock.Now, Wait: func(context.Context, time.Duration) error { return context.Canceled },
	})
}

// DS-05: a message of a DM the platform took but no phone of the person got within ten minutes gives the
// AI that operates the connection one notice, naming the connection, the chat and the message id; a
// message delivered or read in those ten minutes gives none.
func TestDS05AnUndeliveredDMIsNoticedOnce(t *testing.T) {
	clock := testkit.NewClock(time.Now())
	e := receiptsEnv(t, testkit.WithClock(clock.Now))
	chat := e.dmChat(t, dmA)
	n := &notifier{}
	r := e.watching(t, clock, n, true)
	ctx := context.Background()

	r.Sent(ctx, e.conn.ID, chat, "OUT1")
	r.Sent(ctx, e.conn.ID, chat, "OUT2")
	require.Equal(t, connectors.DeliveryNotice, r.Sweep(ctx), "nothing is due yet")

	clock.Advance(connectors.DeliveryNotice - time.Minute)
	require.Equal(t, time.Minute, r.Sweep(ctx), "one minute to wait for the first message")
	require.Empty(t, n.list(), "a notice comes only after ten minutes")

	r.Receipt(ctx, e.conn.ID, connectors.Receipt{MessageIDs: []string{"OUT2"}, State: connectors.ReceiptDelivered})
	clock.Advance(time.Minute)
	r.Sweep(ctx)
	notices := n.list()
	require.Len(t, notices, 1, "one notice for the message still undelivered")
	notice := notices[0]
	require.Contains(t, notice, "message OUT1")
	require.Contains(t, notice, `connection "wa"`)
	require.Contains(t, notice, "Customer")
	require.Contains(t, notice, "no phone of the person got it within 10 minutes")
	require.Contains(t, notice, "first message from the phone")
	require.NotContains(t, notice, "OUT2", "a message delivered in time gives no notice")

	r.Sweep(ctx)
	require.Len(t, n.list(), 1, "one notice per message, never repeated")
}

// DS-05: a group message is not watched (a group receipt would only say that someone got it), and a
// platform that reports no receipts has nothing to watch.
func TestDS05GroupsAndPlatformsWithoutReceiptsAreNotWatched(t *testing.T) {
	clock := testkit.NewClock(time.Now())
	e := receiptsEnv(t, testkit.WithClock(clock.Now))
	e.emit(text(groupID, "G1", "hello"))
	e.drain(t)
	n := &notifier{}
	r := e.watching(t, clock, n, true)
	r.Sent(context.Background(), e.conn.ID, e.chatID(t, groupID), "OUT-G")

	e.emit(dmText(dmA, "D1", "oi"))
	e.drain(t)
	plain := newInboundEnv(t, testkit.WithClock(clock.Now)) // no receipts
	plainChat := plain.dmChat(t, dmA)
	plainR := plain.watching(t, clock, n, false)
	plainR.Sent(context.Background(), plain.conn.ID, plainChat, "OUT-P")

	clock.Advance(connectors.DeliveryNotice)
	r.Sweep(context.Background())
	plainR.Sweep(context.Background())
	require.Empty(t, n.list())
}

// DS-05: at most 1000 messages of one connection are watched, the oldest dropped first; a restart forgets
// what waits, so those messages get no notice.
func TestDS05TheWatchIsBoundedAndInMemory(t *testing.T) {
	clock := testkit.NewClock(time.Now())
	e := receiptsEnv(t, testkit.WithClock(clock.Now))
	chat := e.dmChat(t, dmA)
	n := &notifier{}
	r := e.watching(t, clock, n, true)
	ctx := context.Background()

	for i := range connectors.MaxWatchedSends + 1 {
		r.Sent(ctx, e.conn.ID, chat, fmt.Sprintf("M%d", i))
	}
	clock.Advance(connectors.DeliveryNotice)
	r.Sweep(ctx)
	notices := strings.Join(n.list(), "\n")
	require.Equal(t, connectors.MaxWatchedSends, strings.Count(notices, "WhatsApp took message "))
	require.NotContains(t, notices, "message M0 ", "the oldest is dropped")
	require.Contains(t, notices, "message M1 ")
	require.Contains(t, notices, fmt.Sprintf("message M%d ", connectors.MaxWatchedSends))

	// What waits lives in memory: a restart has nothing to notice.
	r.Sent(ctx, e.conn.ID, chat, "AFTER")
	restarted := e.watching(t, clock, n, true)
	clock.Advance(connectors.DeliveryNotice)
	require.Equal(t, connectors.DeliveryNotice, restarted.Sweep(ctx), "nothing waits after a restart")
	require.Len(t, n.list(), connectors.MaxWatchedSends)
}

// DS-05: the notice reaches the AI that operates the connection through the notice frames it already gets,
// once, and names its connection, chat and message.
func TestDS05TheOperatorGetsTheNotice(t *testing.T) {
	clock := testkit.NewClock(time.Now())
	e := receiptsEnv(t, testkit.WithClock(clock.Now))
	chat := e.dmChat(t, dmA)
	conn, resp := e.alice.Token(dto.TokenKindAgent, "laptop").DialAgent("relay")
	require.NotNil(t, conn, "upgrade refused: %d %s", resp.Status, resp.Body)
	t.Cleanup(conn.Close)
	conn.Welcome(connectortest.Timeout)

	e.connectionSend(t, chat, "no phone there")
	e.inst.WaitSend(t)
	clock.Advance(connectors.DeliveryNotice)
	e.env.App.Receipts.Sweep(context.Background())

	notice := conn.Notice(connectortest.Timeout)
	require.Empty(t, notice.Room.ID, "a notice of a connection, not of a room")
	require.Contains(t, notice.Text, "message ext-1")
	require.Contains(t, notice.Text, `connection "wa"`)
	require.Contains(t, notice.Text, "Customer")
	e.env.App.Receipts.Sweep(context.Background())
	conn.ExpectNone(300 * time.Millisecond)
}

// DS-05: a receipt can come before the send that created its message returns (the caption of a file is
// delivered while the file still uploads). The send then finds it: no notice, for its own id or for a later
// message it created; a receipt older than ten minutes is forgotten and does not settle a new send.
func TestDS05AReceiptBeforeItsSendReturnsSettlesIt(t *testing.T) {
	clock := testkit.NewClock(time.Now())
	e := receiptsEnv(t, testkit.WithClock(clock.Now))
	chat := e.dmChat(t, dmA)
	n := &notifier{}
	r := e.watching(t, clock, n, true)
	ctx := context.Background()

	r.Receipt(ctx, e.conn.ID, connectors.Receipt{MessageIDs: []string{"CAPTION"}, State: connectors.ReceiptDelivered})
	r.Sent(ctx, e.conn.ID, chat, "CAPTION", "FILE")
	r.Receipt(ctx, e.conn.ID, connectors.Receipt{MessageIDs: []string{"PART2"}, State: connectors.ReceiptRead})
	r.Sent(ctx, e.conn.ID, chat, "TEXT", "PART2")

	r.Receipt(ctx, e.conn.ID, connectors.Receipt{MessageIDs: []string{"OLD"}, State: connectors.ReceiptDelivered})
	clock.Advance(connectors.DeliveryNotice)
	r.Sweep(ctx)
	r.Sent(ctx, e.conn.ID, chat, "OLD")

	clock.Advance(connectors.DeliveryNotice)
	r.Sweep(ctx)
	notices := strings.Join(n.list(), "\n")
	require.NotContains(t, notices, "CAPTION")
	require.NotContains(t, notices, "TEXT")
	require.Contains(t, notices, "message OLD ", "a receipt older than ten minutes is forgotten")
}

// DS-03: a receipt that came before the send returned gives the kept message its status once the send
// keeps it.
func TestDS03AReceiptBeforeItsSendReturnsKeepsTheStatus(t *testing.T) {
	e := receiptsEnv(t)
	e.keep(t, 30)
	chat := e.dmChat(t, dmA)
	e.receiptOf(t, connectors.ReceiptRead, "ext-1") // the id the next send gets
	e.connectionSend(t, chat, "on its way")
	e.inst.WaitSend(t)
	require.Eventually(t, func() bool {
		return statusesByText(e.history(t, chat))["on its way"] == dto.DeliveryStatusRead
	}, connectortest.Timeout, 20*time.Millisecond)
}
