package connectors

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wnexous/partyline/internal/api/dto"
	"github.com/wnexous/partyline/internal/platform"
	"github.com/wnexous/partyline/internal/store"
)

// DeliveryNotice is how long a message the AI sent through a connection may wait for a delivery receipt
// before its AI is told (DS-05).
const DeliveryNotice = 10 * time.Minute

// MaxWatchedSends is how many messages of one connection wait for a delivery receipt at most; the oldest
// is dropped first (DS-05). It also bounds the early receipts a connection remembers.
const MaxWatchedSends = 1000

// ReceiptsDeps are the collaborators of Receipts.
type ReceiptsDeps struct {
	Store *store.Store
	// History keeps the status of a kept message (DS-03); nil keeps none.
	History *platform.History
	// Kinds are the connector kinds: only a kind whose platform reports delivery receipts has them
	// (DS-02).
	Kinds *Registry
	// Notify queues a system notice for an AI the way it already gets notices of its connections
	// (DS-05); nil sends none.
	Notify func(agentID, text string) bool
	// Now returns the current time; defaults to time.Now.
	Now func() time.Time
	// Wait sleeps for d or until ctx is done; defaults to a timer. Tests pass a fake clock's.
	Wait   func(ctx context.Context, d time.Duration) error
	Logger *slog.Logger
}

// Receipts applies what a platform reports became of the messages the account sent (DS-02, DS-03): each
// kept message with one of the report's platform ids takes the status delivered or read, never back, and a
// kept send starts as sent (DS-03). It also watches a message the AI sent to a DM and tells its AI when no
// phone of the person got it within DeliveryNotice (DS-05). A receipt is no message: it is never queued,
// delivered, counted or routed (DS-06). What waits for a receipt lives in memory only, so a restart
// forgets it (DS-05).
type Receipts struct {
	d ReceiptsDeps

	mu sync.Mutex
	// waiting holds the messages of each connection that wait for a receipt, oldest first (DS-05).
	waiting map[string][]send
	// early holds the receipts of each connection that named no message waiting for one, oldest first:
	// a receipt can come before the send that created its message returns (a caption is delivered while
	// its file still uploads), and the send then finds it here (DS-03, DS-05). Kept DeliveryNotice.
	early map[string][]earlyReceipt
}

// earlyReceipt is a receipt that came for a message no send was waiting for yet.
type earlyReceipt struct {
	platformID string
	status     dto.DeliveryStatus
	at         time.Time
}

// send is a message the AI sent that waits for its delivery receipt (DS-05).
type send struct {
	connectorID string
	chatID      string
	platformID  string
	at          time.Time
}

// NewReceipts returns a Receipts.
func NewReceipts(d ReceiptsDeps) *Receipts {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Wait == nil {
		d.Wait = sleep
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Receipts{d: d, waiting: map[string][]send{}, early: map[string][]earlyReceipt{}}
}

// reportsReceipts tells whether a connection of the kind has a platform that reports what became of the
// messages the account sent (DS-02).
func reportsReceipts(kinds *Registry, kind string) bool {
	if kinds == nil {
		return false
	}
	k, ok := kinds.Lookup(kind)
	return ok && k.CanReceipts
}

// Receipt applies what the platform says became of messages the account sent (DS-02, DS-03): each kept
// message the connection knows by one of their platform ids takes the status delivered or read, never
// back, and stops waiting for the notice (DS-05). A message the history does not have changes nothing, and
// nothing is queued, delivered or counted (DS-06). Failures are logged without content.
func (r *Receipts) Receipt(ctx context.Context, connectorID string, rec Receipt) {
	if r == nil {
		return
	}
	status, ok := statusOf(rec.State)
	if !ok {
		return
	}
	for _, id := range rec.MessageIDs {
		if id == "" {
			continue
		}
		if r.d.History != nil {
			if _, err := r.d.History.SetStatus(ctx, connectorID, id, status); err != nil && ctx.Err() == nil {
				r.d.Logger.Warn("connectors: delivery status not kept", "connector_id", connectorID, "err", err)
			}
		}
		if !r.settle(connectorID, id) {
			r.remember(connectorID, id, status)
		}
	}
}

// remember keeps a receipt that named no message waiting for one, in case its send has not returned yet:
// the higher status wins, and the oldest of MaxWatchedSends is dropped first.
func (r *Receipts) remember(connectorID, platformID string, status dto.DeliveryStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	held := r.early[connectorID]
	if i := slices.IndexFunc(held, func(e earlyReceipt) bool { return e.platformID == platformID }); i >= 0 {
		if status == dto.DeliveryStatusRead {
			held[i].status = status
		}
		return
	}
	held = append(held, earlyReceipt{platformID: platformID, status: status, at: r.d.Now()})
	if over := len(held) - MaxWatchedSends; over > 0 {
		held = slices.Delete(held, 0, over)
	}
	r.early[connectorID] = held
}

// takeEarly returns the highest status the early receipts of the connection gave any of the ids, and
// forgets them.
func (r *Receipts) takeEarly(connectorID string, ids []string) (dto.DeliveryStatus, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var best dto.DeliveryStatus
	held := slices.DeleteFunc(r.early[connectorID], func(e earlyReceipt) bool {
		if !slices.Contains(ids, e.platformID) {
			return false
		}
		if best != dto.DeliveryStatusRead {
			best = e.status
		}
		return true
	})
	if len(held) == 0 {
		delete(r.early, connectorID)
	} else {
		r.early[connectorID] = held
	}
	return best, best != ""
}

// statusOf is the status a receipt state gives a kept message.
func statusOf(state ReceiptState) (dto.DeliveryStatus, bool) {
	switch state {
	case ReceiptDelivered:
		return dto.DeliveryStatusDelivered, true
	case ReceiptRead:
		return dto.DeliveryStatusRead, true
	}
	return "", false
}

// Sent starts waiting for the delivery receipt of a message the AI sent through the connection (DS-05):
// only a message of a DM on a platform that reports receipts is watched, once. The oldest of the
// connection's MaxWatchedSends messages is dropped when one more arrives; a message the platform gave no id
// to was not taken and is not watched. parts are the other messages the send created (a file after its
// caption): a receipt that came for any of them before the send returned is applied to the kept message
// now, and the send is not watched, since a phone of the person already got it (DS-03, DS-05).
func (r *Receipts) Sent(ctx context.Context, connectorID, chatID, platformID string, parts ...string) {
	if r == nil || platformID == "" {
		return
	}
	if status, ok := r.takeEarly(connectorID, append([]string{platformID}, parts...)); ok {
		if r.d.History != nil {
			if _, err := r.d.History.SetStatus(ctx, connectorID, platformID, status); err != nil && ctx.Err() == nil {
				r.d.Logger.Warn("connectors: delivery status not kept", "connector_id", connectorID, "err", err)
			}
		}
		return
	}
	conn, err := r.d.Store.R().GetConnector(ctx, connectorID)
	if err != nil || !reportsReceipts(r.d.Kinds, conn.Kind) {
		return
	}
	chat, err := r.d.Store.R().GetChat(ctx, chatID)
	if err != nil || chat.Kind != string(dto.ChatKindDM) {
		return // a group receipt says only that someone got it (DS-05)
	}
	w := send{connectorID: connectorID, chatID: chatID, platformID: platformID, at: r.d.Now()}
	r.mu.Lock()
	defer r.mu.Unlock()
	held := r.waiting[connectorID]
	if slices.ContainsFunc(held, func(s send) bool { return s.platformID == platformID }) {
		return
	}
	held = append(held, w)
	if over := len(held) - MaxWatchedSends; over > 0 {
		held = slices.Delete(held, 0, over)
	}
	r.waiting[connectorID] = held
}

// settle stops waiting for the receipt of a message a device of the person got, or the person read
// (DS-05), and tells whether one was waiting.
func (r *Receipts) settle(connectorID, platformID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	before := len(r.waiting[connectorID])
	held := slices.DeleteFunc(r.waiting[connectorID], func(s send) bool { return s.platformID == platformID })
	if len(held) == 0 {
		delete(r.waiting, connectorID)
	} else {
		r.waiting[connectorID] = held
	}
	return len(held) < before
}

// Sweep notices every message that waited DeliveryNotice without a receipt, once (DS-05): the AI that
// operates its connection gets a system notice naming the connection, the chat and the message, and the
// message is dropped, so it is never repeated. It returns how long until the next message is due
// (DeliveryNotice when none waits), which Run sleeps.
func (r *Receipts) Sweep(ctx context.Context) time.Duration {
	if r == nil {
		return DeliveryNotice
	}
	now := r.d.Now()
	next := DeliveryNotice
	var due []send
	r.mu.Lock()
	for connectorID, held := range r.waiting {
		var kept []send
		for _, s := range held {
			if left := s.at.Add(DeliveryNotice).Sub(now); left > 0 {
				kept = append(kept, s)
				next = min(next, left)
				continue
			}
			due = append(due, s)
		}
		if len(kept) == 0 {
			delete(r.waiting, connectorID)
			continue
		}
		r.waiting[connectorID] = kept
	}
	for connectorID, held := range r.early {
		held = slices.DeleteFunc(held, func(e earlyReceipt) bool { return !now.Before(e.at.Add(DeliveryNotice)) })
		if len(held) == 0 {
			delete(r.early, connectorID)
			continue
		}
		r.early[connectorID] = held
	}
	r.mu.Unlock()
	for _, s := range due {
		r.notice(ctx, s)
	}
	return next
}

// notice tells the AI that operates the connection about a message the platform took but no phone of the
// person got within DeliveryNotice (DS-05). A connection or chat deleted meanwhile tells nobody.
func (r *Receipts) notice(ctx context.Context, s send) {
	if r.d.Notify == nil {
		return
	}
	conn, err := r.d.Store.R().GetConnector(ctx, s.connectorID)
	if err != nil || !conn.OperatorIid.Valid {
		return
	}
	chat, err := r.d.Store.R().GetChat(ctx, s.chatID)
	if err != nil || chat.Kind != string(dto.ChatKindDM) {
		return
	}
	r.d.Notify(conn.OperatorIid.String, undeliveredNotice(conn.Name, chat.Title, chat.ExternalID, s.platformID))
}

// Run notices the messages that stay undelivered, until ctx ends (DS-05).
func (r *Receipts) Run(ctx context.Context) error {
	for {
		wait := r.Sweep(ctx)
		if err := r.d.Wait(ctx, wait); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
}

// undeliveredNotice is what the AI that operates a connection is told about a message of a DM the
// platform took but no phone of the person got within DeliveryNotice (DS-05): the connection, the chat
// (its title, or the masked number of its address) and the message id, and the reasons it may be.
func undeliveredNotice(connection, chatTitle, chatExternalID, platformID string) string {
	return "WhatsApp took message " + platformID + " to " + chatName(chatTitle, chatExternalID) +
		" through the connection \"" + connection + "\", but no phone of the person got it within 10 minutes." +
		" The person's phone may be off, or WhatsApp could not reach them (a new contact sometimes needs the" +
		" first message from the phone)."
}

// chatName names a chat in a notice: its title, or the masked number of its platform address when it has
// none (DS-05).
func chatName(title, externalID string) string {
	if name := strings.TrimSpace(title); name != "" {
		return name
	}
	user, _, _ := strings.Cut(externalID, "@")
	if at := strings.IndexByte(user, ':'); at >= 0 {
		user = user[:at] // the device is not part of the chat
	}
	if len(user) > 4 {
		user = user[len(user)-4:]
	}
	if user == "" {
		return "the chat"
	}
	return "+•••• " + user
}
