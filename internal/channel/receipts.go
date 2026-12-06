package channel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/wnexous/partyline/internal/api/dto"
	"github.com/wnexous/partyline/internal/channel/mcp"
)

// queuedNote is what a send tool says of a message queued behind earlier messages to its chat (TP-02c).
const queuedNote = "queued: it goes out after the earlier messages to this chat, in order, by itself; do not send it again"

// registerReceipts adds mark_read and set_presence (TP-04a, TP-03b).
func (t *tools) registerReceipts(srv *mcp.Server) {
	srv.HandleTool(mcp.ToolDef{
		Name:        "mark_read",
		Description: "Mark messages from one of your connections read on the platform, from your own account: WhatsApp shows the sender blue ticks. Give the message_ids of one or more messages of one chat (at most 100). WhatsApp takes read receipts in direct chats only; Telegram and Discord have none (unsupported). Your own messages are skipped. A connection whose read_receipts setting is on marks a message read by itself when you reply to it.",
		InputSchema: schema(`{"type":"object","properties":{"message_ids":{"type":"array","items":{"type":"string"},"description":"message_ids of messages from one chat of a connection you operate"}},"required":["message_ids"]}`),
	}, t.guard(t.markRead))
	srv.HandleTool(mcp.ToolDef{
		Name:        "set_presence",
		Description: "Show the account of a connection you operate online (available) or not (unavailable). Partyline makes an account it showed online unavailable again after 3 minutes without a message through the connection, as it does after typing. While a WhatsApp number is available its phone gets no push notifications, and evolution-go cannot make it unavailable (unsupported): it stays online until evolution-go reconnects the number, so use available sparingly. Telegram and Discord have no presence to set (unsupported).",
		InputSchema: schema(`{"type":"object","properties":{"connection":{"type":"string","description":"the connection_id of a connection you operate"},"state":{"type":"string","enum":["available","unavailable"]}},"required":["connection","state"]}`),
	}, t.guard(t.setPresence))
}

// markRead marks messages that arrived on one of the AI's connections read (TP-04a).
func (t *tools) markRead(ctx context.Context, args json.RawMessage) (string, error) {
	var a struct {
		MessageIDs []string `json:"message_ids"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	ids := make([]string, 0, len(a.MessageIDs))
	for _, id := range a.MessageIDs {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return "", errors.New("message_ids is required: the message_ids of messages from one chat of your connections")
	}
	var res dto.MarkPlatformReadResult
	if err := t.api.json(ctx, http.MethodPost, "agent/messages/read", nil, dto.MarkPlatformReadRequest{MessageIDs: ids}, &res); err != nil {
		return "", err
	}
	if res.Marked == 0 {
		return "nothing to mark: your own messages, and messages without a platform id, get no read receipt", nil
	}
	return "marked read (" + strconv.Itoa(res.Marked) + ")", nil
}

// setPresence shows the account of a connection the AI operates available or not (TP-03b).
func (t *tools) setPresence(ctx context.Context, args json.RawMessage) (string, error) {
	var a struct {
		Connection string `json:"connection"`
		State      string `json:"state"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if err := required("connection", a.Connection, "state", a.State); err != nil {
		return "", err
	}
	var res dto.SetPresenceResult
	path := "agent/connections/" + url.PathEscape(strings.TrimSpace(a.Connection)) + "/presence"
	if err := t.api.json(ctx, http.MethodPost, path, nil, dto.SetPresenceRequest{State: dto.PresenceState(strings.TrimSpace(a.State))}, &res); err != nil {
		return "", err
	}
	if res.State == dto.PresenceAvailable {
		return "available; Partyline makes it unavailable again after " + strconv.Itoa(res.FallbackSeconds/60) +
			" minutes without a message through the connection, where the platform allows", nil
	}
	return string(res.State), nil
}
