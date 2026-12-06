package whatsapp

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/wnexous/partyline/internal/connectors"
)

var (
	_ connectors.Typist     = (*Connector)(nil)
	_ connectors.Presencer  = (*Connector)(nil)
	_ connectors.ReadMarker = (*Connector)(nil)
)

// Why the connector cannot do what it is asked; the AI reads them (TP-03b, TP-04a).
const (
	// noUnavailable: evolution-go marks the account unavailable only when the number (re)connects.
	noUnavailable = "evolution-go has no call that marks the WhatsApp account unavailable: it goes unavailable " +
		"again when evolution-go reconnects the number. While it is available the phone of the number gets no push notifications"
	// noGroupReceipts: /message/markread names the chat as the sender of the messages.
	noGroupReceipts = "WhatsApp read receipts can be sent in direct chats only: evolution-go cannot name the sender of a message in a group"
)

// Typing shows "typing" (or "recording") in the chat with POST /message/presence and returns when it is
// over (TP-01c). evolution-go marks the account available first (WhatsApp shows a chat state only from an
// available account), sends composing to the canonical JID, refreshes it every 5 s, waits for delay and
// sends paused, all before it answers. The delay field of /send/text does none of the first three, so the
// message is sent afterwards, without one.
func (c *Connector) Typing(ctx context.Context, t connectors.Typing) error {
	inst, jid, ok := SplitChatID(t.ChatID)
	if !ok {
		return errors.New("invalid chat id")
	}
	if inst != c.instance {
		return ErrOtherInstance
	}
	body := map[string]any{"number": jid, "state": "composing", "isAudio": t.Recording, "delay": t.Duration.Milliseconds()}
	return c.instanceCall(ctx, inst, http.MethodPost, "/message/presence", body, nil)
}

// SetPresence marks the account available (TP-03). evolution-go has no call that sets the account's
// presence; POST /message/presence marks it available before it sends a chat state, so the connector sends
// paused (which shows nothing) to the account's own number. Unavailable is unsupported: evolution-go sends it
// only when the number (re)connects, and /instance/reconnect restarts the WhatsApp session.
func (c *Connector) SetPresence(ctx context.Context, available bool) error {
	if !available {
		return &connectors.UnsupportedError{Reason: noUnavailable}
	}
	if c.instance == "" {
		return errors.New(instanceChoiceDetail)
	}
	if _, err := c.token(ctx, c.instance); err != nil {
		return err
	}
	c.mu.Lock()
	number := instanceNumber(c.instances[c.instance].JID)
	c.mu.Unlock()
	if number == "" {
		return errors.New("evolution-go does not say which number the instance is: is it connected?")
	}
	body := map[string]any{"number": number + "@s.whatsapp.net", "state": "paused"}
	return c.instanceCall(ctx, c.instance, http.MethodPost, "/message/presence", body, nil)
}

// MarkRead marks messages of a direct chat read with POST /message/markread (blue ticks, TP-04a).
// evolution-go passes the chat as the sender of the messages, which is right in a direct chat and wrong in a
// group, so a group is unsupported.
func (c *Connector) MarkRead(ctx context.Context, r connectors.ReadReceipt) error {
	inst, jid, ok := SplitChatID(r.ChatID)
	if !ok {
		return errors.New("invalid chat id")
	}
	if inst != c.instance {
		return ErrOtherInstance
	}
	if strings.HasSuffix(jid, "@g.us") {
		return &connectors.UnsupportedError{Reason: noGroupReceipts}
	}
	ids := make([]string, len(r.Messages))
	for i, m := range r.Messages {
		ids[i] = m.ID
	}
	return c.instanceCall(ctx, inst, http.MethodPost, "/message/markread", map[string]any{"id": ids, "number": jid}, nil)
}
