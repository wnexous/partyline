package telegram

import (
	"context"
	"strconv"
	"time"

	"github.com/wnexous/partyline/internal/connectors"
)

var _ connectors.Typist = (*Connector)(nil)

// typingRefresh is how often a chat action is sent again: Telegram shows one for 5 s or until the bot sends
// a message.
const typingRefresh = 4 * time.Second

// Typing shows "typing" (or "recording a voice message") in the chat with sendChatAction, again every 4 s,
// for the duration (TP-01c).
func (c *Connector) Typing(ctx context.Context, t connectors.Typing) error {
	action := "typing"
	if t.Recording {
		action = "record_voice"
	}
	var chatID any = t.ChatID
	if id, err := strconv.ParseInt(t.ChatID, 10, 64); err == nil {
		chatID = id
	}
	return connectors.KeepShowing(ctx, t.Duration, typingRefresh, c.wait, func() error {
		return c.call(ctx, "sendChatAction", map[string]any{"chat_id": chatID, "action": action}, nil)
	})
}
