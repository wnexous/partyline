package connectors

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/wnexous/partyline/internal/access"
	"github.com/wnexous/partyline/internal/store/db"
)

const (
	// MaxReadThrough is how many earlier messages of a chat a reply marks read at most (TP-04b).
	MaxReadThrough = 50
	// MaxMarkRead is how many messages one mark_read names at most (TP-04a).
	MaxMarkRead = 100
	// receiptTimeout bounds one read receipt call to the platform.
	receiptTimeout = 15 * time.Second
)

// ReadInput names messages of one chat of a connection the AI operates to mark read (TP-04a).
type ReadInput struct {
	AgentID     string
	ConnectorID string
	// ChatID is Partyline's id of the chat.
	ChatID string
	Items  []ReadItem
}

// ReadItem is a message of the AI's queue to mark read.
type ReadItem struct {
	// ID is the item's Partyline id, ExternalID its platform id and SenderID who wrote it on the platform.
	ID         string
	ExternalID string
	SenderID   string
	// FromSelf tells that the account itself wrote it: there is nothing to mark.
	FromSelf bool
}

// operated returns the connection when the AI operates it: access.ErrNotFound for a connection that does
// not exist, ErrNotOperator otherwise (CID-03).
func (s *Sends) operated(ctx context.Context, agentID, connectorID string) (db.Connector, error) {
	conn, err := s.d.Store.R().GetConnector(ctx, connectorID)
	if errors.Is(err, sql.ErrNoRows) {
		return db.Connector{}, access.ErrNotFound
	}
	if err != nil {
		return db.Connector{}, err
	}
	if !conn.OperatorIid.Valid || conn.OperatorIid.String != agentID {
		return db.Connector{}, ErrNotOperator
	}
	return conn, nil
}

// label is how the connection's kind is named ("WhatsApp (evolution-go)"), or its name when unknown.
func (s *Sends) label(conn db.Connector) string {
	if s.d.Kinds != nil {
		if k, ok := s.d.Kinds.Lookup(conn.Kind); ok && k.Label != "" {
			return k.Label
		}
	}
	return conn.Kind
}

// MarkRead marks messages of one chat read on the platform, from the account the AI operates (TP-04a), and
// returns how many it marked: the account's own messages, and those without a platform id, are skipped. A
// connection that does not exist is access.ErrNotFound, an AI that does not operate it ErrNotOperator, a
// chat that is not one of its chats ErrUnknownChat; a platform without read receipts, or a chat where it has
// none, is an *UnsupportedError that says so.
func (s *Sends) MarkRead(ctx context.Context, in ReadInput) (int, error) {
	conn, err := s.operated(ctx, in.AgentID, in.ConnectorID)
	if err != nil {
		return 0, err
	}
	chat, err := s.d.Store.R().GetChat(ctx, in.ChatID)
	switch {
	case errors.Is(err, sql.ErrNoRows), err == nil && chat.ConnectorID != conn.ID:
		return 0, ErrUnknownChat
	case err != nil:
		return 0, err
	}
	receipt := ReadReceipt{ChatID: chat.ExternalID}
	ids := make([]string, 0, len(in.Items))
	for _, it := range in.Items {
		if it.FromSelf || it.ExternalID == "" {
			continue
		}
		receipt.Messages = append(receipt.Messages, ReadMessage{ID: it.ExternalID, SenderID: it.SenderID})
		ids = append(ids, it.ID)
	}
	if len(receipt.Messages) == 0 {
		return 0, nil
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptTimeout)
	err = s.d.Transport.MarkRead(callCtx, conn.ID, receipt)
	cancel()
	if errors.Is(err, ErrReadReceiptsUnsupported) {
		return 0, &UnsupportedError{Reason: s.label(conn) + " has no read receipts"}
	}
	if err != nil {
		return 0, err
	}
	err = s.d.Store.WithTx(ctx, func(q *db.Queries) error { return q.MarkPlatformItemsRead(ctx, ids) })
	return len(ids), err
}

// MarkReadThrough marks the message at seq of the AI's queue and the earlier messages of its chat that
// Partyline has not marked read yet (at most MaxReadThrough, newest first) read, when the connection's
// read_receipts setting is on (TP-04b). It runs before a reply and never fails it: a failure is logged.
func (s *Sends) MarkReadThrough(ctx context.Context, agentID, connectorID, chatID string, seq int64) {
	conn, err := s.d.Store.R().GetConnector(ctx, connectorID)
	if err != nil || !conn.ReadReceipts {
		return
	}
	rows, err := s.d.Store.R().ListUnreadPlatformItemsThrough(ctx, db.ListUnreadPlatformItemsThroughParams{
		AgentID: agentID, ChatID: chatID, Seq: seq, Limit: MaxReadThrough,
	})
	if err != nil || len(rows) == 0 {
		return
	}
	in := ReadInput{AgentID: agentID, ConnectorID: connectorID, ChatID: chatID, Items: make([]ReadItem, len(rows))}
	for i, r := range rows {
		in.Items[i] = ReadItem{ID: r.ID, ExternalID: r.ExternalID, SenderID: r.SenderID}
	}
	if _, err := s.MarkRead(ctx, in); err != nil {
		level := slog.LevelWarn
		if isUnsupported(err) {
			level = slog.LevelInfo // a group on WhatsApp, or a platform without receipts: nothing to fix
		}
		s.d.Logger.Log(ctx, level, "connectors: read receipts of a reply not sent", "connector_id", connectorID, "err", err)
	}
}

// SetPresence shows the account of a connection the AI operates available or unavailable (TP-03b). An
// account made available falls back to unavailable after PresenceIdle without a send. A connection that does
// not exist is access.ErrNotFound, an AI that does not operate it ErrNotOperator; a platform without
// presence, or one that cannot set this one, is an *UnsupportedError that says so.
func (s *Sends) SetPresence(ctx context.Context, agentID, connectorID string, available bool) error {
	conn, err := s.operated(ctx, agentID, connectorID)
	if err != nil {
		return err
	}
	if s.d.Presence != nil {
		err = s.d.Presence.Set(ctx, conn.ID, available)
	} else {
		err = s.d.Transport.SetPresence(ctx, conn.ID, available)
	}
	if errors.Is(err, ErrPresenceUnsupported) {
		return &UnsupportedError{Reason: s.label(conn) + " has no presence to set"}
	}
	return err
}
