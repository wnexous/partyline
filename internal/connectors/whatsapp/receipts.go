package whatsapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wnexous/partyline/internal/connectors"
)

// The event evolution-go sends for what became of the messages the account sent, when the instance is
// subscribed to READ_RECEIPT (DS-01, DS-02), and the two states it names whose receipt is a delivery
// receipt: Delivered (a device of the recipient got it) and Read (the person read it). Any other state,
// ReadSelf among them, says nothing about a send.
const (
	receiptEvent     = "Receipt"
	receiptDelivered = "delivered"
	receiptRead      = "read"
)

// ErrNotReceipt means the event is not a delivery receipt Partyline handles (DS-02): another event, a
// receipt of another instance, or one whose state is neither Delivered nor Read.
var ErrNotReceipt = errors.New("not a delivery receipt")

// receiptEventPayload is a Receipt event of evolution-go: the envelope carries the state, the data is
// whatsmeow's events.Receipt. Only the message ids are used: the chat a receipt names may be the
// recipient's LID even when the message was sent to a phone JID, so it identifies nothing (DS-03).
type receiptEventPayload struct {
	Event        string `json:"event"`
	InstanceName string `json:"instanceName"`
	State        string `json:"state"`
	Data         struct {
		Chat       string          `json:"Chat"`
		Sender     string          `json:"Sender"`
		IsFromMe   bool            `json:"IsFromMe"`
		IsGroup    bool            `json:"IsGroup"`
		MessageIDs []string        `json:"MessageIDs"`
		Timestamp  json.RawMessage `json:"Timestamp"`
		Type       string          `json:"Type"`
	} `json:"data"`
}

// ParseReceipt turns a Receipt payload of the instance into the receipt the connector reports (DS-02):
// Delivered or Read for each message id it names. Another event, a receipt of another instance, any other
// state and a receipt that names no message are ErrNotReceipt.
func ParseReceipt(payload []byte, instance string) (connectors.Receipt, error) {
	var ev receiptEventPayload
	if err := json.Unmarshal(payload, &ev); err != nil {
		return connectors.Receipt{}, fmt.Errorf("decode receipt: %w", err)
	}
	if ev.Event != receiptEvent || ev.InstanceName != instance {
		return connectors.Receipt{}, ErrNotReceipt
	}
	var state connectors.ReceiptState
	switch strings.ToLower(strings.TrimSpace(ev.State)) {
	case receiptDelivered:
		state = connectors.ReceiptDelivered
	case receiptRead:
		state = connectors.ReceiptRead
	default:
		return connectors.Receipt{}, ErrNotReceipt
	}
	ids := make([]string, 0, len(ev.Data.MessageIDs))
	for _, id := range ev.Data.MessageIDs {
		if id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return connectors.Receipt{}, ErrNotReceipt
	}
	return connectors.Receipt{MessageIDs: ids, State: state}, nil
}

// handleReceipt reports what a receipt frame says became of the messages the account sent (DS-02). A frame
// that is not a Delivered or Read receipt of the connection's instance is ignored.
func (c *Connector) handleReceipt(ctx context.Context, h connectors.Handler, data []byte) {
	var f Frame
	if err := json.Unmarshal(data, &f); err != nil {
		c.log.Warn("whatsapp: undecodable frame")
		return
	}
	rec, err := ParseReceipt([]byte(f.Payload), c.instance)
	if errors.Is(err, ErrNotReceipt) {
		return
	}
	if err != nil {
		c.log.Warn("whatsapp: undecodable receipt", "instance", c.instance)
		return
	}
	h.Receipt(ctx, rec)
}
