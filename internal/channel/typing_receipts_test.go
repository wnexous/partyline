package channel

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/api/dto"
	"github.com/wnexous/partyline/internal/connectors"
)

// TP-01b: reply, send_message and send_file take an optional boolean typing that says when to use it.
func TestTypingArgumentInTheSchemas(t *testing.T) {
	e := newChanEnv(t)
	s := e.connected(e.options())
	s.send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	seen := map[string]bool{}
	for _, item := range s.response()["result"].(map[string]any)["tools"].([]any) {
		tool := item.(map[string]any)
		name := tool["name"].(string)
		props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
		switch name {
		case "reply", "send_message", "send_file":
			prop := props["typing"].(map[string]any)
			require.Equal(t, "boolean", prop["type"], name)
			require.Contains(t, prop["description"], "typing setting decides", name)
			seen[name] = true
		case "mark_read":
			require.Equal(t, "array", props["message_ids"].(map[string]any)["type"])
			require.Contains(t, tool["description"], "direct chats only")
			seen[name] = true
		case "set_presence":
			require.Equal(t, []any{"available", "unavailable"}, props["state"].(map[string]any)["enum"])
			require.Contains(t, tool["description"], "push notifications")
			seen[name] = true
		default:
			require.NotContains(t, props, "typing", name)
		}
	}
	require.Len(t, seen, 5)
}

// TP-05: the instructions tell the AI about typing, queued, mark_read, set_presence and the notification
// caveat, in every harness.
func TestInstructionsNameTypingAndReceipts(t *testing.T) {
	for _, text := range []string{Instructions, ToolsOnlyInstructions, OmpInstructions} {
		for _, want := range []string{"typing: true or false", `"queued"`, "mark_read (message_ids", "set_presence (connection", "no push notifications"} {
			require.Contains(t, text, want)
		}
	}
}

// TP-01b: the typing argument reaches the platform: a reply, a send and a file with typing true show typing
// first; false sends at once.
func TestToolsPassTyping(t *testing.T) {
	c := newConnectionChan(t)
	id := c.enqueue(c.dm, "M1", "oi")
	s := c.connected(c.options())

	text, isErr := s.call("reply", toolArgs("message_id", id, "text", "olá", "typing", true))
	require.False(t, isErr, text)
	require.Equal(t, "sent", text)
	text, isErr = s.call("send_message", toolArgs("connection", c.conn, "chat", c.group.ID, "text", "bom dia", "typing", true))
	require.False(t, isErr, text)
	text, isErr = s.call("send_message", toolArgs("connection", c.conn, "chat", c.group.ID, "text", "at once", "typing", false))
	require.False(t, isErr, text)
	path := filepath.Join(t.TempDir(), "voice.ogg")
	require.NoError(t, os.WriteFile(path, []byte("synthetic voice"), 0o600))
	text, isErr = s.call("send_file", toolArgs("connection", c.conn, "chat", c.dm.ID, "path", path, "typing", true))
	require.False(t, isErr, text)
	require.Equal(t, []connectors.Typing{
		{ChatID: dmChatExternal, Duration: time.Second},
		{ChatID: groupChatExternal, Duration: time.Second},
		{ChatID: dmChatExternal, Recording: true, Duration: connectors.RecordingTime},
	}, c.inst.Typings())
}

// TP-02c: a message that waits behind earlier ones to its chat is answered queued, which is no error, and it
// goes out by itself.
func TestToolSaysQueued(t *testing.T) {
	require.Equal(t, queuedNote, platformSent(dto.PlatformSendResult{ID: "x", Status: dto.PlatformSendStatusQueued}))
	require.Contains(t, queuedNote, "do not send it again")
}

// TP-04a: mark_read marks messages of one chat read and says how many; the account's own messages only is
// nothing to mark; messages of two chats, and an unsupported platform, are tool errors with why.
func TestToolMarkRead(t *testing.T) {
	c := newConnectionChan(t)
	a := c.enqueue(c.dm, "M1", "oi")
	b := c.enqueue(c.dm, "M2", "tudo bem?")
	g := c.enqueue(c.group, "G1", "team")
	s := c.connected(c.options())

	text, isErr := s.call("mark_read", map[string]any{"message_ids": []string{a, b}})
	require.False(t, isErr, text)
	require.Equal(t, "marked read (2)", text)
	require.Equal(t, []connectors.ReadReceipt{{ChatID: dmChatExternal, Messages: []connectors.ReadMessage{
		{ID: "M1", SenderID: "5511999990000"}, {ID: "M2", SenderID: "5511999990000"},
	}}}, c.inst.Reads())

	text, isErr = s.call("mark_read", map[string]any{"message_ids": []string{a, g}})
	require.True(t, isErr)
	require.Contains(t, text, "one chat")
	text, isErr = s.call("mark_read", map[string]any{"message_ids": []string{" "}})
	require.True(t, isErr)
	require.Contains(t, text, "message_ids is required")

	c.inst.SetReadError(&connectors.UnsupportedError{Reason: "WhatsApp read receipts can be sent in direct chats only"})
	text, isErr = s.call("mark_read", map[string]any{"message_ids": []string{g}})
	require.True(t, isErr)
	require.Contains(t, text, "direct chats only")
}

// TP-03b: set_presence sets the account's presence and says when an available account falls back; a platform
// that cannot is a tool error with why.
func TestToolSetPresence(t *testing.T) {
	c := newConnectionChan(t)
	s := c.connected(c.options())
	text, isErr := s.call("set_presence", toolArgs("connection", c.conn, "state", "available"))
	require.False(t, isErr, text)
	require.Contains(t, text, "unavailable again after 3 minutes")
	text, isErr = s.call("set_presence", toolArgs("connection", c.conn, "state", "unavailable"))
	require.False(t, isErr, text)
	require.Equal(t, "unavailable", text)
	require.Equal(t, []bool{true, false}, c.inst.Presences())

	c.inst.SetPresenceError(&connectors.UnsupportedError{Reason: "evolution-go has no call that marks the WhatsApp account unavailable"})
	text, isErr = s.call("set_presence", toolArgs("connection", c.conn, "state", "unavailable"))
	require.True(t, isErr)
	require.Contains(t, text, "evolution-go has no call")
	text, isErr = s.call("set_presence", toolArgs("connection", c.conn, "state", "away"))
	require.True(t, isErr)
	require.Contains(t, text, "available or unavailable")
}

// TP-04b: with the connection's read_receipts on, the reply tool marks the message it answers read before
// the answer goes out.
func TestToolReplyMarksReadWhenOn(t *testing.T) {
	c := newConnectionChan(t)
	on := true
	c.alice.Patch("/api/v1/connectors/"+c.conn, dto.UpdateConnectorRequest{ReadReceipts: &on}).RequireStatus(http.StatusOK)
	id := c.enqueue(c.dm, "M1", "oi")
	s := c.connected(c.options())
	text, isErr := s.call("reply", toolArgs("message_id", id, "text", "olá"))
	require.False(t, isErr, text)
	require.Equal(t, []string{"read " + dmChatExternal, "send " + dmChatExternal + " olá"}, c.inst.Trace())

	c.inst.SetReadError(errors.New("platform down"))
	text, isErr = s.call("reply", toolArgs("message_id", c.enqueue(c.dm, "M2", "?"), "text", "still answers"))
	require.False(t, isErr, text)
	require.Equal(t, "still answers", c.inst.Sent()[1].Text)
}
