// Package connectors is the framework every chat platform plugs into (AD-007): the kind
// registry with its declarative config schema, the connector service and endpoints' logic,
// the manager that supervises running connectors, the inbound pipeline that queues platform
// messages for the AI that operates the connection and the sends an AI makes through it.
package connectors

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/wnexous/partyline/internal/connectors/safehttp"
)

// Connector is one running platform account. Implementations live in their own package
// (internal/connectors/<kind>) and are created by their Kind's New.
type Connector interface {
	// Run connects and blocks until ctx is done or the transport fails. It reports
	// StatusConnected through h once the platform accepted the connection and hands every
	// received message to h.Inbound. A returned error is shown (redacted) as the connector's
	// status and Run is called again after a backoff.
	Run(ctx context.Context, h Handler) error
	// Send delivers a message to a chat and returns the platform message id.
	Send(ctx context.Context, m Outbound) (externalID string, err error)
}

// Reactor is implemented by connectors that can react to a chat message with an emoji
// (REACT-01). Connectors without it fail reaction deliveries with ErrReactionsUnsupported.
type Reactor interface {
	React(ctx context.Context, r Reaction) error
}

// Reaction is an emoji reaction to a message of a chat.
type Reaction struct {
	// ChatID is the platform chat id.
	ChatID string
	// TargetID is the platform id of the message reacted to; TargetSenderID is its sender's
	// platform id (empty when Partyline sent that message).
	TargetID       string
	TargetSenderID string
	// TargetFromMe tells that the account itself wrote the target (typed on its device).
	TargetFromMe bool
	Emoji        string
	// Created, when set, is called with the platform id of the message the reaction created, for a
	// platform that reports the account's own messages: the echo of a reaction is then not mistaken
	// for something typed on the account (CID-14, CID-33).
	Created func(platformID string)
	// MessageID, RoomID, AuthorName and CreatedAt describe the room's reaction message, for
	// platforms that show them (the webhook payload).
	MessageID  string
	RoomID     string
	AuthorName string
	CreatedAt  time.Time
}

// Typist is implemented by connectors whose platform shows a chat that the account is typing or recording
// (TP-01c). A connector without it shows nothing and does not wait.
type Typist interface {
	// Typing shows the activity in the chat for t.Duration and returns once it has passed, ready for the
	// message to follow; it returns early with an error when ctx ends or the platform refuses.
	Typing(ctx context.Context, t Typing) error
}

// Typing is an activity to show in a chat before a message.
type Typing struct {
	// ChatID is the platform chat id.
	ChatID string
	// Recording shows "recording" (an audio follows) instead of "typing".
	Recording bool
	Duration  time.Duration
}

// Presencer is implemented by connectors whose platform account can be shown online (available) or
// offline (TP-03). A platform that can do only one of them answers the other with an *UnsupportedError.
type Presencer interface {
	SetPresence(ctx context.Context, available bool) error
}

// ReceiptState is what a platform reports became of a message the account sent (DS-02).
type ReceiptState string

// The states a delivery receipt reports (DS-02).
const (
	// ReceiptDelivered means a device of the recipient got the message.
	ReceiptDelivered ReceiptState = "delivered"
	// ReceiptRead means the person read the message.
	ReceiptRead ReceiptState = "read"
)

// Receipt is what a platform reports became of messages the account sent (DS-02): each of their platform
// ids, and whether a device of the recipient got them or the person read them. It names no chat: WhatsApp
// may name the recipient by LID even when the message went to a phone JID, so only the ids identify a
// message (DS-03).
type Receipt struct {
	MessageIDs []string
	State      ReceiptState
}

// ReadMarker is implemented by connectors whose platform shows the sender that a message was read
// (TP-04a). A chat where the platform cannot is answered with an *UnsupportedError.
type ReadMarker interface {
	MarkRead(ctx context.Context, r ReadReceipt) error
}

// ReadReceipt names messages of one chat to mark read.
type ReadReceipt struct {
	// ChatID is the platform chat id.
	ChatID   string
	Messages []ReadMessage
}

// ReadMessage is a message to mark read: its platform id and its sender's platform id.
type ReadMessage struct {
	ID       string
	SenderID string
}

// HistoryFetcher is implemented by connectors whose platform sends the past of a chat when asked
// (CH-08): the messages come back later through Handler.Inbound, marked Backfill.
type HistoryFetcher interface {
	FetchHistory(ctx context.Context, r HistoryRequest) error
}

// HistoryRequest asks the platform for up to Count messages of a chat older than Anchor.
type HistoryRequest struct {
	// ChatID is the platform chat id.
	ChatID string
	// Anchor is the oldest message of the chat Partyline knows: its platform id, whether the account
	// wrote it and when.
	AnchorID       string
	AnchorFromSelf bool
	AnchorAt       time.Time
	Count          int
}

// UnsupportedError is a request the platform of a connection cannot serve, with why.
type UnsupportedError struct{ Reason string }

func (e *UnsupportedError) Error() string { return e.Reason }

// ChatLister is implemented by connectors whose platform can list chats (CON-09).
type ChatLister interface {
	ListChats(ctx context.Context) ([]ChatInfo, error)
}

// Handler receives what a running connector observes.
type Handler interface {
	// Inbound handles one received message; it never fails from the connector's view.
	Inbound(ctx context.Context, m Inbound)
	// Status reports a status change with a detail text (an error message for StatusError).
	Status(s Status, detail string)
	// MigrateChat moves a chat to a new platform id (a Telegram group upgraded to a
	// supergroup), keeping its rooms. It does nothing when the old id is unknown or the new
	// id is already a chat.
	MigrateChat(ctx context.Context, oldID, newID string)
	// Account reports how the platform names the connector's own account ("@bot",
	// "+•••• 1234"), which the operator's contact page shows (ACC-07). Connectors call it once
	// connected and again when the name changes; an empty label clears it.
	Account(label string)
	// Receipt reports what the platform says became of messages the account sent (DS-02). A receipt is
	// no message: nothing is queued, delivered, counted or routed (DS-06).
	Receipt(ctx context.Context, r Receipt)
}

// Status is the runtime state of a connector; the values match dto.ConnectorStatus.
type Status string

// Connector states.
const (
	StatusStopped    Status = "stopped"
	StatusConnecting Status = "connecting"
	StatusConnected  Status = "connected"
	StatusError      Status = "error"
)

// Inbound is a message received from a platform, normalized.
type Inbound struct {
	// ChatID is the platform chat id; ChatTitle and ChatKind (group, dm, channel) describe it.
	ChatID    string
	ChatTitle string
	ChatKind  string
	// MessageID is the platform message id, used to drop repeats (CON-10).
	MessageID string
	// SenderID, SenderAltID and SenderName identify the person inside the chat.
	SenderID    string
	SenderAltID string
	SenderName  string
	// FromSelf marks messages sent by the connector's own account (CON-12): typed on its device or
	// the echo of a Partyline send, which the pipeline tells apart (CID-14).
	FromSelf bool
	// MentionsAccount tells that the message mentions the connector's own account, in the syntax
	// of the platform (CID-12). Only the connector knows; replies to the account are recognised by
	// the pipeline.
	MentionsAccount bool
	// Kind is a dto.MessageKind value (text, image, ...); empty means text.
	Kind string
	Text string
	// ReplyToID is the platform id of the message this one replies to: the quoted message, or the
	// target of a reaction, an edit or a delete.
	ReplyToID string
	// Quote is the message this one quotes, nil when it quotes none (QC-01..QC-03). A reaction, an
	// edit or a delete names its target in ReplyToID and quotes nothing.
	Quote *Quote
	Media []Media
	At    time.Time
	// Backfill marks a message of the chat's past that the platform sent because the AI asked for it
	// (CH-08): it is added to the chat's history only, never delivered as a new message, and its media
	// are not downloaded.
	Backfill bool
}

// ReactionRemoved is the text of a reaction event that takes the sender's reaction away.
const ReactionRemoved = "(reaction removed)"

// Quote is the message an inbound message quotes, as the platform event tells it.
type Quote struct {
	// ID is the platform id of the quoted message.
	ID string
	// Preview is the short preview QuotePreview makes of it, empty when the event does not carry
	// the quoted message (QC-02).
	Preview string
	// FromSelf tells that the connector's own account wrote the quoted message, as far as the
	// platform event tells; the pipeline also knows the account's messages it has seen (QC-03).
	FromSelf bool
}

// Media is an inbound file. Open is called by the inbound pipeline only when the message is routed to a
// room: once, or again after a download that failed on the way (MediaRetryDelays), so each call starts
// the download anew.
type Media struct {
	Name string
	Mime string
	// Size is the size in bytes when known in advance, else 0.
	Size int64
	Open func(ctx context.Context) (io.ReadCloser, error)
}

// Outbound is a message an AI sends through a connection to one of its chats.
type Outbound struct {
	// ChatID is the platform chat id.
	ChatID string
	Text   string
	// ReplyToID and ReplyToSenderID quote a message that came from (or was sent to) the
	// same chat; both are empty otherwise.
	ReplyToID       string
	ReplyToSenderID string
	Files           []OutFile
	// MessageID, RoomID, AuthorName and CreatedAt describe the message, for platforms that show
	// them (e.g. the webhook payload). A send belongs to no room: RoomID is empty.
	MessageID  string
	RoomID     string
	AuthorName string
	CreatedAt  time.Time
	// Created, when set, is called with the platform id of each message the send created: the
	// parts of a long text and every file, not only the first. A platform that reports the
	// account's own messages echoes them all back (ACC-05).
	Created func(platformID string)
	// Unsigned tells that the author operates the connector's account, which is always so
	// (CID-15, CID-16): a platform that puts the author in the text leaves the author line out.
	// AuthorName still names the author for platforms that carry it as data.
	Unsigned bool
}

// Signature is the author line to put in the text: the author's name, unless the author is the
// account's operator.
func (o Outbound) Signature() string {
	if o.Unsigned {
		return ""
	}
	return o.AuthorName
}

// OutFile is an attachment of an outbound message. Open returns its content from the start as a
// stream, never held in memory by Partyline: a connector may call it more than once (a request the
// transport sends again reopens it) and closes every reader it opened. Size is its exact size in
// bytes.
type OutFile struct {
	ID   string
	Name string
	Mime string
	Size int64
	Open func() (io.ReadCloser, error)
	// AsDocument sends the file as a document (a file kept byte for byte, with its name) whatever its
	// MIME type, where the platform would otherwise send a photo, a video or an audio it recompresses
	// (AD-01). A platform whose files are always documents ignores it.
	AsDocument bool
}

// ChatInfo is a chat listed by a ChatLister.
type ChatInfo struct {
	ID    string
	Title string
	Kind  string
}

// Deps are what a Kind's New receives besides the config.
type Deps struct {
	// ID is the connector id.
	ID string
	// Logger is scoped to the connector; never log message text or secrets with it.
	Logger *slog.Logger
	// UserAgent is "partyline/<version>" for platform HTTP calls.
	UserAgent string
	// FileURL returns a signed download link of a stored attachment, valid 10 minutes, for
	// platforms that fetch files by URL (the webhook payload); nil when unavailable.
	FileURL func(attachmentID string) string
	// OutFileLink registers an outbound file for a platform to download from Partyline and returns
	// its one-time link plus the function that takes it down; "" when the file cannot be linked.
	// Nil when this server offers no such link (LFL-01, LFL-02).
	OutFileLink func(f OutFile) (url string, release func())
	// AllowPrivateNetworks lets the connector reach non-public addresses, and
	// PrivateAllowlist the listed ones only; HTTPClient and StreamClient apply both
	// (CON-13).
	AllowPrivateNetworks bool
	PrivateAllowlist     *safehttp.Allowlist
	// MaxMediaBytes is the single-request limit (PARTYLINE_MAX_UPLOAD_MB), which bounds what a
	// connector holds in memory at once, such as the inline media of a WebSocket frame; 0 means
	// DefaultMaxMedia.
	MaxMediaBytes int64
	// MaxFileBytes is the largest file (PARTYLINE_MAX_FILE_MB), which bounds the media a connector
	// downloads as a stream into the blob store (LF-04); 0 means DefaultMaxFile.
	MaxFileBytes int64
	// Replays remembers accepted hook signatures across restarts (HOOK-05); nil for kinds
	// without InboundHook or in tests.
	Replays Replays
	// KeepsHistory tells whether the connection keeps its chat history now (CH-01): a connector whose
	// platform can send a chat's past subscribes to it only then (CH-10). Nil keeps none. The connector
	// is restarted when the retention is turned on or off.
	KeepsHistory func(ctx context.Context) bool
}

// Keeps calls d.KeepsHistory; false when it is nil.
func (d Deps) Keeps(ctx context.Context) bool {
	return d.KeepsHistory != nil && d.KeepsHistory(ctx)
}

// Response caps (CON-13, S8).
const (
	// MaxJSONResponse bounds a JSON/API answer of a platform.
	MaxJSONResponse = 4 << 20
	// DefaultMaxMedia is the media cap when Deps.MaxMediaBytes is unset (the default
	// upload limit).
	DefaultMaxMedia = 95 << 20
	// DefaultMaxFile is the file cap when Deps.MaxFileBytes is unset (the default largest file).
	DefaultMaxFile = 5 << 30
)

// MediaLimit is the largest media a connector holds in memory at once: the single-request limit.
func (d Deps) MediaLimit() int64 {
	if d.MaxMediaBytes > 0 {
		return d.MaxMediaBytes
	}
	return DefaultMaxMedia
}

// FileLimit is the largest media download, streamed to disk: the largest file (LF-04).
func (d Deps) FileLimit() int64 {
	if d.MaxFileBytes > 0 {
		return d.MaxFileBytes
	}
	return DefaultMaxFile
}

// HTTPClient returns the client for request/response platform calls: the network policy
// of the deps, no redirects, the timeout (0: none) and a response cap (CON-13).
func (d Deps) HTTPClient(timeout time.Duration, maxResponse int64) *http.Client {
	return safehttp.NewClient(safehttp.Options{
		AllowPrivate: d.AllowPrivateNetworks, Allowlist: d.PrivateAllowlist, Timeout: timeout, MaxResponseBytes: maxResponse,
	})
}

// JSONClient returns a client for JSON/API calls, capped at MaxJSONResponse (S8).
func (d Deps) JSONClient(timeout time.Duration) *http.Client {
	return d.HTTPClient(timeout, MaxJSONResponse)
}

// MediaClient returns a client for media downloads, which stream to disk: capped at the largest
// file (S8, LF-04).
func (d Deps) MediaClient(timeout time.Duration) *http.Client {
	return d.HTTPClient(timeout, d.FileLimit())
}

// StreamClient returns the client for WebSocket handshakes under the same network policy.
func (d Deps) StreamClient() *http.Client {
	return safehttp.NewStreamClient(d.AllowPrivateNetworks, d.PrivateAllowlist)
}

// MaxHookBody is the largest accepted body of POST /api/v1/hooks/{connector_id}.
const MaxHookBody = 64 << 10

// HookRequest is a request to POST /api/v1/hooks/{connector_id}.
type HookRequest struct {
	// Timestamp and Signature are the X-Partyline-Timestamp and X-Partyline-Signature headers.
	Timestamp string
	Signature string
	Body      []byte
	// RemoteIP is the client address, used to rate-limit invalid requests per IP.
	RemoteIP string
}

// HookReceiver is implemented by connectors of kinds with InboundHook: they receive
// messages over HTTP instead of a platform connection.
type HookReceiver interface {
	// ReceiveHook checks and handles one request. It returns ErrBadSignature,
	// ErrRateLimited, ErrReplayed, ErrNotRunning, a *validation.Error for a bad payload, or nil when the
	// message was accepted.
	ReceiveHook(ctx context.Context, r HookRequest) error
}

// Errors of HookReceiver.
var (
	// ErrBadSignature means the signature or the timestamp of a hook request is invalid.
	ErrBadSignature = errors.New("invalid signature or timestamp")
	// ErrRateLimited means a hook received too many requests.
	ErrRateLimited = errors.New("too many requests")
	// ErrReplayed means a hook request with the same signature was already accepted.
	ErrReplayed = errors.New("request already received")
)
