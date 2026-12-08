package connectors

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wnexous/partyline/internal/access"
	"github.com/wnexous/partyline/internal/api/dto"
	"github.com/wnexous/partyline/internal/events"
	"github.com/wnexous/partyline/internal/platform"
	"github.com/wnexous/partyline/internal/store"
	"github.com/wnexous/partyline/internal/store/db"
	"github.com/wnexous/partyline/internal/validation"
)

// Errors of Sends.Send.
var (
	// ErrNotOperator means the AI that sends is not the operator of the connection (CID-03).
	ErrNotOperator = errors.New("only the AI that operates the connection can send through it")
	// ErrUnknownChat means the chat is not a chat of the connection (CID-17), and not an address its
	// platform lets the operator start a chat at either (CID-31).
	ErrUnknownChat = errors.New("the chat does not belong to the connection")
	// ErrNewChatRateLimited means the AI started too many chats on its connections lately (CID-31).
	ErrNewChatRateLimited = errors.New("too many new chats")
	// ErrFilesUnsupported means the platform of the connection has no media send (CID-32).
	ErrFilesUnsupported = errors.New("the platform of the connection cannot be sent files")
	// ErrNoReactionTarget means the message to react to has no platform id: the platform gave it none
	// (CID-33).
	ErrNoReactionTarget = errors.New("the message has no platform id to react to")
)

const (
	// SendAttemptTimeout bounds one attempt to send through a connection: the synchronous one
	// Send makes and each retry of the worker (CID-18).
	SendAttemptTimeout = 15 * time.Second
	// SendFileTimeout bounds the one attempt to send a file: an upload takes longer than a text
	// (CID-32). A large file gets a second more for every MB on top (FileAttemptTimeout).
	SendFileTimeout = 90 * time.Second
	// SendRetention is how long a finished send keeps its row, which holds no text: long enough
	// for a reply to a message the account sent to be recognized under mentions-only (CID-12),
	// short enough not to be a log of what the AI sends.
	SendRetention = 30 * 24 * time.Hour

	// noLongerOperator is why a send fails without being tried again when the AI that made it was
	// replaced as the connection's operator while it waited for a retry (CID-03).
	noLongerOperator = "the AI no longer operates this connection"

	// maxSendAttempts is how many attempts a send gets before it is failed (CID-18).
	maxSendAttempts = 5

	// interruptedFile is why a send of a file fails when the process that was sending it died (CID-32).
	interruptedFile = "interrupted by a restart: the file was not kept"

	// waitingEarlier is why a send waits: an earlier send to its chat has not gone out yet (TP-02b).
	waitingEarlier = "waiting for an earlier message to this chat, which the platform has not taken yet"
	// fileBehindEarlier is why a file fails at once behind such a send: a file is not kept (CID-32).
	fileBehindEarlier = "an earlier message to this chat has not gone out yet and a file is not kept: send it again once that message went out"

	// QueueWait is how long a send of a text waits for its turn and its attempt before the AI is told it is
	// queued; it then goes out in order by itself (TP-02c). A file waits for its attempt however long.
	QueueWait = 15 * time.Second

	// typingSlack bounds a typing call beyond the time it shows.
	typingSlack = 15 * time.Second

	// maxFileName is the longest file name a send takes, in bytes.
	maxFileName = 255

	sendPoll     = time.Second
	sendBatch    = 50
	purgeBatch   = 1000
	maxSendError = 500
)

// sendBackoff is the wait after the given failed attempt: 2 s · 2^(attempt-1) (CID-18).
func sendBackoff(attempt int) time.Duration {
	return 2 * time.Second << max(attempt-1, 0)
}

// Transport sends a message through a running connection; the Manager implements it. Its errors
// carry no secrets (the Manager redacts them).
type Transport interface {
	Send(ctx context.Context, connectorID string, m Outbound) (platformID string, err error)
	// React sends a reaction; ErrReactionsUnsupported when the platform has none (CID-33).
	React(ctx context.Context, connectorID string, r Reaction) error
	// Typing shows typing in a chat and returns once it has; ErrTypingUnsupported when the platform shows
	// none (TP-01c).
	Typing(ctx context.Context, connectorID string, t Typing) error
	// SetPresence shows the account available or not; ErrPresenceUnsupported when it has no presence (TP-03).
	SetPresence(ctx context.Context, connectorID string, available bool) error
	// MarkRead marks messages read; ErrReadReceiptsUnsupported when the platform has no read receipts
	// (TP-04a).
	MarkRead(ctx context.Context, connectorID string, r ReadReceipt) error
}

// SendsDeps are the collaborators of Sends.
type SendsDeps struct {
	Store     *store.Store
	Transport Transport
	// Sent remembers the platform ids of what is sent, so that the inbound pipeline can tell the
	// echo of a send from something typed on the account (CID-14); nil remembers nothing, and
	// only the record of the sends then tells them apart.
	Sent *SentIDs
	// History keeps what is sent in the chat's history when the connection keeps one (CH-02); nil keeps
	// nothing.
	History *platform.History
	// Receipts watches the messages a send puts on a platform that reports what became of them (DS-05);
	// nil watches nothing.
	Receipts *Receipts
	// Kinds are the connector kinds: the Address of a connection's kind says which names it takes as a
	// chat it has not heard from yet (CID-31). Without it a send goes only to chats the connection has.
	Kinds *Registry
	// Bus announces the chats a send creates; defaults to a bus nobody listens to.
	Bus *events.Bus
	// AllowNewChat says whether an AI may start one more chat now, and counts it; the API wires the
	// registry's limit of 10 an hour. Nil allows everything. It is asked only when a chat is about to
	// be created, never for a chat the connection has.
	AllowNewChat func(agentID string) bool
	// Now returns the current time; defaults to time.Now.
	Now    func() time.Time
	Logger *slog.Logger
	// AttemptTimeout bounds one attempt; defaults to SendAttemptTimeout. FileAttemptTimeout bounds the
	// attempt of a send with a file; defaults to SendFileTimeout.
	AttemptTimeout     time.Duration
	FileAttemptTimeout time.Duration
	// PollInterval is how often the worker looks for retries that are due; defaults to 1 s.
	PollInterval time.Duration
	// QueueWait is how long a text send waits for its attempt before it answers queued (TP-02c); defaults
	// to QueueWait.
	QueueWait time.Duration
	// Presence keeps the accounts of connections that type available while they send (TP-03a); nil sets no
	// presence by itself, and SetPresence then calls the Transport directly.
	Presence *Presence
}

// Sends sends what an AI answers through a connection it operates (AD-015): to a chat of the
// connection, as the account itself, never signed. A send is attempted once, right away, and a
// failure keeps it pending for the worker, which retries it with a doubling backoff (2 s first) and
// gives up after five attempts. Nothing but ids, states and errors is kept: the text is deleted
// when the send is over (CID-15, CID-16, CID-18).
type Sends struct {
	d         SendsDeps
	running   atomic.Bool
	recovered atomic.Bool
	// lanes send one message at a time to each chat, in order (TP-02a); order makes the order in which
	// sends join a lane the order of their ids.
	lanes lanes
	order sync.Mutex
}

// NewSends returns a Sends service; Run starts its worker.
func NewSends(d SendsDeps) *Sends {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Bus == nil {
		d.Bus = events.NewBus()
	}
	if d.AttemptTimeout <= 0 {
		d.AttemptTimeout = SendAttemptTimeout
	}
	if d.FileAttemptTimeout <= 0 {
		d.FileAttemptTimeout = SendFileTimeout
	}
	if d.PollInterval <= 0 {
		d.PollInterval = sendPoll
	}
	if d.QueueWait <= 0 {
		d.QueueWait = QueueWait
	}
	return &Sends{d: d}
}

// SendInput is an answer of an AI through its connection.
type SendInput struct {
	// AgentID is the AI that sends: it must operate the connection (CID-03).
	AgentID     string
	ConnectorID string
	// ChatID is Partyline's id of the chat, a chat of ConnectorID (CID-17); or else the address of a
	// chat the connection has not heard from yet (a phone number, a Telegram chat id, ...), which the
	// kind of the connection accepts and which the send then creates (CID-31).
	ChatID string
	Text   string
	// ReplyTo is the platform's id of the message to quote, empty for a plain message; a platform
	// that cannot quote sends the text alone (CID-15).
	ReplyTo string
	// File, when set, is a file sent with the text as its caption (CID-32). It is read for the one
	// attempt and never kept, so the send is attempted once and a platform that refuses it fails it.
	File *SendFile
	// Typing, when set, decides whether the send shows typing first, whatever the connection's setting
	// (TP-01b).
	Typing *bool
}

// SendFile is the file of a send (CID-32): its content is read by reference, as a stream, never held
// in memory (LF-04).
type SendFile struct {
	Name string
	Mime string
	// Size is the exact size of the content in bytes.
	Size int64
	// Open returns the content from its start. It may be called more than once, as when a platform
	// request is sent again, and the caller closes every reader it gets. What it reads from (a blob,
	// a temporary file) stays until Send returns.
	Open func() (io.ReadCloser, error)
	// AsDocument asks the platform to take the file as a document, kept as it is, whatever its MIME
	// type (AD-01).
	AsDocument bool
}

// BytesFile is a SendFile whose content is data, for small files built in memory.
func BytesFile(name, mime string, data []byte) *SendFile {
	return &SendFile{Name: name, Mime: mime, Size: int64(len(data)), Open: func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(data)), nil
	}}
}

// FileTooLargeError refuses a file larger than the platform of the connection takes (LF-05).
type FileTooLargeError struct {
	// Max is the platform's limit in bytes and Platform the label of the connection's kind.
	Max      int64
	Platform string
}

func (e *FileTooLargeError) Error() string {
	return fmt.Sprintf("the file is larger than %s takes (%d bytes)", e.Platform, e.Max)
}

// FileAttemptTimeout bounds the attempt to send a file of size bytes: base, and a second more for
// every MB, so that a large file has the time its upload takes at 1 MB/s.
func FileAttemptTimeout(base time.Duration, size int64) time.Duration {
	return base + time.Duration(max(size, 0)>>20)*time.Second
}

// Check refuses what Send would refuse before it stores or sends anything, and changes nothing: a
// connection that does not exist is access.ErrNotFound, an AI that does not operate it (also while
// nobody does) ErrNotOperator, a chat that is neither one of its chats nor an address its platform
// accepts ErrUnknownChat and an unusable text a *validation.Error on text. A caller that limits how
// much an AI sends calls it first, so that a refused request does not count against the limit and the
// AI keeps seeing why it was refused.
func (s *Sends) Check(ctx context.Context, in SendInput) error {
	_, err := s.plan(ctx, in)
	return err
}

// sendPlan is what a send is going to do: the chat it goes to, or the chat to create first.
type sendPlan struct {
	chat   db.Chat
	create *ChatInfo
	// typing is the connection's setting (TP-01b).
	typing bool
}

// plan makes the checks of Check, in its order, and says where the send goes (CID-03, CID-17, CID-31).
func (s *Sends) plan(ctx context.Context, in SendInput) (sendPlan, error) {
	conn, err := s.d.Store.R().GetConnector(ctx, in.ConnectorID)
	if errors.Is(err, sql.ErrNoRows) {
		return sendPlan{}, access.ErrNotFound
	}
	if err != nil {
		return sendPlan{}, err
	}
	if !conn.OperatorIid.Valid || conn.OperatorIid.String != in.AgentID {
		return sendPlan{}, ErrNotOperator
	}
	if in.File != nil {
		if err := s.fileFits(conn, in.File.Size); err != nil {
			return sendPlan{}, err
		}
	}
	p, err := s.destination(ctx, conn, in.ChatID)
	if err != nil {
		return sendPlan{}, err
	}
	p.typing = conn.Typing
	return p, validateContent(in.Text, in.File)
}

// fileFits refuses a file the connection's kind cannot send: ErrFilesUnsupported without a media send
// (CID-32), a *FileTooLargeError over the platform's own limit (LF-05).
func (s *Sends) fileFits(conn db.Connector, size int64) error {
	limit, platform, err := s.fileLimit(conn)
	if err != nil {
		return err
	}
	if limit > 0 && size > limit {
		return &FileTooLargeError{Max: limit, Platform: platform}
	}
	return nil
}

// fileLimit is the largest file the connection's platform takes (0: no limit of its own) and the label
// of its kind; ErrFilesUnsupported when it takes none.
func (s *Sends) fileLimit(conn db.Connector) (int64, string, error) {
	if s.d.Kinds == nil {
		return 0, "", ErrFilesUnsupported
	}
	kind, ok := s.d.Kinds.Lookup(conn.Kind)
	if !ok || !kind.CanSendFiles {
		return 0, "", ErrFilesUnsupported
	}
	if kind.FileLimit == nil {
		return kind.MaxFileBytes, kind.Label, nil
	}
	cfg, err := Decode(nil, conn.ConfigJson, nil) // the public fields only, as for an address
	if err != nil {
		return 0, "", err
	}
	return kind.MaxFile(cfg), kind.Label, nil
}

// FileLimit is the largest file the platform of a connection takes (0: no limit of its own) with the
// label of its kind, for a caller that reads a file as it arrives and would stop at it (LF-05):
// access.ErrNotFound for a connection that does not exist, ErrFilesUnsupported for a platform without
// files. It says nothing of who may send.
func (s *Sends) FileLimit(ctx context.Context, connectorID string) (int64, string, error) {
	conn, err := s.d.Store.R().GetConnector(ctx, connectorID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", access.ErrNotFound
	}
	if err != nil {
		return 0, "", err
	}
	return s.fileLimit(conn)
}

// CheckFile refuses a file of size bytes that the AI could not send through the connection, before
// any byte of it is uploaded (LF-05): a connection that does not exist is access.ErrNotFound, an AI
// that does not operate it ErrNotOperator, a platform without a media send ErrFilesUnsupported and a
// file over the platform's limit a *FileTooLargeError. It changes nothing; Send checks again.
func (s *Sends) CheckFile(ctx context.Context, agentID, connectorID string, size int64) error {
	conn, err := s.d.Store.R().GetConnector(ctx, connectorID)
	if errors.Is(err, sql.ErrNoRows) {
		return access.ErrNotFound
	}
	if err != nil {
		return err
	}
	if !conn.OperatorIid.Valid || conn.OperatorIid.String != agentID {
		return ErrNotOperator
	}
	return s.fileFits(conn, size)
}

// destination finds the chat a send to ref goes to: a chat of the connection by its id, else an
// address the kind of the connection accepts, which is the chat of that address when the connection
// has one and otherwise a chat to create. Anything else, the id of a chat of another connection
// included, is an unknown chat.
func (s *Sends) destination(ctx context.Context, conn db.Connector, ref string) (sendPlan, error) {
	chat, err := s.d.Store.R().GetChat(ctx, ref)
	switch {
	case err == nil && chat.ConnectorID == conn.ID:
		return sendPlan{chat: chat}, nil
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return sendPlan{}, err
	}
	info, ok := s.address(conn, ref)
	if !ok {
		return sendPlan{}, ErrUnknownChat
	}
	chat, err = s.d.Store.R().GetChatByExternalID(ctx, db.GetChatByExternalIDParams{ConnectorID: conn.ID, ExternalID: info.ID})
	switch {
	case err == nil:
		return sendPlan{chat: chat}, nil
	case !errors.Is(err, sql.ErrNoRows):
		return sendPlan{}, err
	}
	return sendPlan{create: &info}, nil
}

// address asks the connection's kind whether ref is an address it can start a chat at (CID-31).
func (s *Sends) address(conn db.Connector, ref string) (ChatInfo, bool) {
	return kindAddress(s.d.Kinds, conn, ref)
}

// kindAddress asks the connection's kind whether ref is an address of a chat on its platform (CID-31).
// The kind sees the public fields of the connection's config only.
func kindAddress(kinds *Registry, conn db.Connector, ref string) (ChatInfo, bool) {
	if kinds == nil {
		return ChatInfo{}, false
	}
	kind, ok := kinds.Lookup(conn.Kind)
	if !ok || kind.Address == nil {
		return ChatInfo{}, false
	}
	cfg, err := Decode(nil, conn.ConfigJson, nil)
	if err != nil {
		return ChatInfo{}, false
	}
	return kind.Address(cfg, ref)
}

// Send stores the answer after the checks of Check and makes one attempt, under SendAttemptTimeout,
// through the connection, once the sends to the same chat made before it are over: the messages of a chat
// go out one at a time, in order, each after its typing when it types (TP-01, TP-02). The result is sent
// when the platform took the message; when it refused or did not answer in time the send is pending, the
// result carries the reason and the worker retries it (CID-18). A text that is not attempted within
// QueueWait is answered queued and goes out in order by itself (TP-02c). The attempt is not abandoned when
// ctx is done: the caller going away does not unsend a message in flight. A send to an address the
// connection has no chat for first creates the chat, unless the AI started too many lately
// (ErrNewChatRateLimited, CID-31).
func (s *Sends) Send(ctx context.Context, in SendInput) (dto.PlatformSendResult, error) {
	p, err := s.plan(ctx, in)
	if err != nil {
		return dto.PlatformSendResult{}, err
	}
	chat, err := s.chatOf(ctx, in, p)
	if err != nil {
		return dto.PlatformSendResult{}, err
	}
	typing := p.typing
	if in.Typing != nil {
		typing = *in.Typing
	}
	id, now := store.NewID(), s.d.Now().UnixMilli()
	// The row is created claimed (sending): the worker only takes pending sends. It joins its chat's lane in
	// the order of its id, so that the lane and the record agree on which send came first (TP-02b).
	s.order.Lock()
	err = s.d.Store.WithTx(ctx, func(q *db.Queries) error {
		return q.InsertPlatformSend(ctx, db.InsertPlatformSendParams{
			ID: id, ConnectorID: in.ConnectorID, ChatID: chat.ID, AgentID: in.AgentID, Text: in.Text,
			ReplyToExternalID: in.ReplyTo, Once: in.File != nil, Typing: typing, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now,
		})
	})
	if err != nil {
		s.order.Unlock()
		return dto.PlatformSendResult{}, err
	}
	t := s.lanes.join(chat.ID)
	s.order.Unlock()

	done := make(chan sendOutcome, 1)
	rec := context.WithoutCancel(ctx)
	go func() {
		res, err := s.inTurn(rec, t, chat.ID, id, delivery{file: in.File})
		done <- sendOutcome{res: res, err: err}
	}()
	if in.File != nil { // a file is not kept: its request waits for its attempt (CID-32)
		o := <-done
		return o.res, o.err
	}
	timer := time.NewTimer(s.d.QueueWait)
	defer timer.Stop()
	select {
	case o := <-done:
		return o.res, o.err
	case <-timer.C:
		return dto.PlatformSendResult{ID: id, Status: dto.PlatformSendStatusQueued}, nil
	}
}

// sendOutcome is what an attempt made in a send's turn came to.
type sendOutcome struct {
	res dto.PlatformSendResult
	err error
}

// inTurn waits for the send's turn in its chat's lane and attempts it there, unless an earlier send to the
// chat is not over yet (one that waits for a retry, or one that joined the lane after it, a retry of the
// worker): a text then waits as pending behind it and the worker sends it after; a file, which is not kept,
// fails (TP-02b).
func (s *Sends) inTurn(ctx context.Context, t *turn, chatID, id string, d delivery) (dto.PlatformSendResult, error) {
	t.wait()
	defer t.release()
	blocked, err := s.blocked(ctx, chatID, id)
	if err != nil {
		return dto.PlatformSendResult{}, err
	}
	if !blocked {
		return s.attempt(ctx, id, d)
	}
	if d.file != nil {
		send, err := s.d.Store.R().GetPlatformSend(ctx, id)
		if err != nil {
			return dto.PlatformSendResult{}, err
		}
		return s.fail(ctx, send, 0, fileBehindEarlier, true)
	}
	now := s.d.Now().UnixMilli()
	err = s.d.Store.WithTx(ctx, func(q *db.Queries) error {
		return q.DeferPlatformSend(ctx, db.DeferPlatformSendParams{NextAttemptAt: now, LastError: waitingEarlier, UpdatedAt: now, ID: id})
	})
	return dto.PlatformSendResult{ID: id, Status: dto.PlatformSendStatusPending, Error: waitingEarlier}, err
}

// blocked tells whether a send to the chat made before this one is not over yet (TP-02b).
func (s *Sends) blocked(ctx context.Context, chatID, id string) (bool, error) {
	n, err := s.d.Store.R().CountEarlierOpenPlatformSends(ctx, db.CountEarlierOpenPlatformSendsParams{ChatID: chatID, ID: id})
	return n > 0, err
}

// chatOf is the chat a planned send goes to, created now when it is a new one (CID-31): the AI's
// allowance for new chats is spent first, and the chat is announced like any discovered chat. The
// chat is kept whatever becomes of the first message: the platform refusing it does not unmake it.
func (s *Sends) chatOf(ctx context.Context, in SendInput, p sendPlan) (db.Chat, error) {
	if p.create == nil {
		return p.chat, nil
	}
	if s.d.AllowNewChat != nil && !s.d.AllowNewChat(in.AgentID) {
		return db.Chat{}, ErrNewChatRateLimited
	}
	return UpsertChat(ctx, s.d.Store, s.d.Bus, in.ConnectorID, *p.create, time.Time{}, s.d.Now())
}

// ReactInput is a reaction of an AI to a message that arrived on its connection (CID-33).
type ReactInput struct {
	// AgentID is the AI that reacts: it must operate the connection (CID-03).
	AgentID     string
	ConnectorID string
	// ChatID is Partyline's id of the chat the message arrived in, a chat of ConnectorID.
	ChatID string
	// TargetID is the platform's id of the message reacted to, TargetSenderID the platform's id of whoever
	// wrote it, and TargetFromSelf tells that the account itself did.
	TargetID       string
	TargetSenderID string
	TargetFromSelf bool
	// Emoji is one emoji; surrounding white space is dropped.
	Emoji string
}

// CheckReaction refuses what React would refuse before it records or sends anything, and changes nothing:
// a connection that does not exist is access.ErrNotFound, an AI that does not operate it ErrNotOperator,
// a platform without reactions ErrReactionsUnsupported, a chat that is not one of its chats ErrUnknownChat,
// a message without a platform id ErrNoReactionTarget and anything but one emoji a *validation.Error on
// emoji (CID-33). A caller that limits how much an AI sends calls it first, as for a send.
func (s *Sends) CheckReaction(ctx context.Context, in ReactInput) error {
	_, err := s.planReaction(ctx, in)
	return err
}

func (s *Sends) planReaction(ctx context.Context, in ReactInput) (ReactInput, error) {
	conn, err := s.d.Store.R().GetConnector(ctx, in.ConnectorID)
	if errors.Is(err, sql.ErrNoRows) {
		return in, access.ErrNotFound
	}
	if err != nil {
		return in, err
	}
	if !conn.OperatorIid.Valid || conn.OperatorIid.String != in.AgentID {
		return in, ErrNotOperator
	}
	if !s.canReact(conn) {
		return in, ErrReactionsUnsupported
	}
	chat, err := s.d.Store.R().GetChat(ctx, in.ChatID)
	switch {
	case errors.Is(err, sql.ErrNoRows), err == nil && chat.ConnectorID != conn.ID:
		return in, ErrUnknownChat
	case err != nil:
		return in, err
	}
	if in.TargetID == "" {
		return in, ErrNoReactionTarget
	}
	in.Emoji = strings.TrimSpace(in.Emoji)
	if !validation.OneEmoji(in.Emoji) { // REACT-05
		check := validation.Check{}
		check.Add("emoji", "must be one emoji")
		return in, check.Err()
	}
	return in, nil
}

// canReact tells whether the connection's kind has reactions (CID-33).
func (s *Sends) canReact(conn db.Connector) bool {
	if s.d.Kinds == nil {
		return false
	}
	kind, ok := s.d.Kinds.Lookup(conn.Kind)
	return ok && kind.CanReact
}

// React sends the reaction after the checks of CheckReaction, once: it is recorded as a send of the AI
// without text, attempted at once under AttemptTimeout through the connection, and a platform that
// refuses it, or does not answer in time, fails it with the reason; nothing tries again (CID-33). The
// record is what makes the echo of the reaction, which a platform that reports the account's own messages
// sends back, recognizable (CID-14).
func (s *Sends) React(ctx context.Context, in ReactInput) (dto.PlatformSendResult, error) {
	in, err := s.planReaction(ctx, in)
	if err != nil {
		return dto.PlatformSendResult{}, err
	}
	id, now := store.NewID(), s.d.Now().UnixMilli()
	err = s.d.Store.WithTx(ctx, func(q *db.Queries) error {
		return q.InsertPlatformSend(ctx, db.InsertPlatformSendParams{
			ID: id, ConnectorID: in.ConnectorID, ChatID: in.ChatID, AgentID: in.AgentID, ReplyToExternalID: in.TargetID,
			Once: true, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now,
		})
	})
	if err != nil {
		return dto.PlatformSendResult{}, err
	}
	return s.attempt(context.WithoutCancel(ctx), id, delivery{react: &in})
}

// validateContent checks what a send holds: a text, or a file with an optional caption (CID-32).
func validateContent(text string, file *SendFile) error {
	if file == nil {
		return validateAnswer(text)
	}
	check := validation.Check{}
	if utf8.RuneCountInString(text) > dto.MaxTextLength {
		check.Add("text", "must have at most 16000 characters")
	}
	switch {
	case file.Size <= 0 || file.Open == nil:
		check.Add("file", "must not be empty")
	case !plainFileName(file.Name):
		check.Add("file", "must have a name of at most 255 bytes without a path or control characters")
	}
	return check.Err()
}

// plainFileName reports whether name is a file name and not a path: something, at most maxFileName bytes,
// without a separator or a control character.
func plainFileName(name string) bool {
	if name == "" || len(name) > maxFileName || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return false
	}
	return strings.IndexFunc(name, unicode.IsControl) < 0
}

// validateAnswer applies the message limits (MSG-02): at least one character that is not white
// space, at most dto.MaxTextLength characters.
func validateAnswer(text string) error {
	check := validation.Check{}
	if utf8.RuneCountInString(text) > dto.MaxTextLength {
		check.Add("text", "must have at most 16000 characters")
	}
	if strings.TrimSpace(text) == "" {
		check.Add("text", "must not be empty")
	}
	return check.Err()
}

// delivery is what one attempt of a send does besides the text: it sends a file (CID-32) or reacts
// (CID-33). Both are attempted once, with what the request brought and nothing keeps.
type delivery struct {
	file  *SendFile
	react *ReactInput
}

// attempt sends the claimed send once and records the outcome, also when ctx ends meanwhile, so that
// the send is not left in flight. A send of a file or a reaction (once) is attempted only here, by the
// request that made it: it is never retried, so a refusal fails it.
func (s *Sends) attempt(ctx context.Context, id string, d delivery) (dto.PlatformSendResult, error) {
	row, err := s.d.Store.R().GetPlatformSendAttempt(ctx, id)
	if err != nil {
		return dto.PlatformSendResult{}, err
	}
	send := row.PlatformSend
	rec := context.WithoutCancel(ctx)
	if !row.OperatorIid.Valid || row.OperatorIid.String != send.AgentID {
		// CID-03: only the connection's operator sends through it; the owner chose another AI
		// while this send waited for its retry. Nothing was tried, so the attempts stay.
		return s.fail(rec, send, int(send.Attempts), noLongerOperator, true)
	}
	if send.Once && d.file == nil && d.react == nil { // nothing keeps a file: this is a retry that should not exist
		return s.fail(rec, send, int(send.Attempts)+1, interruptedFile, true)
	}
	created := &createdIDs{}
	out := Outbound{
		ChatID: row.ChatExternalID, Text: send.Text, ReplyToID: send.ReplyToExternalID, ReplyToSenderID: row.ReplyToSenderID,
		MessageID: send.ID, AuthorName: row.AgentName, CreatedAt: time.UnixMilli(send.CreatedAt).UTC(),
		// The account is the AI's own: no author line, whoever the AI is (CID-15, CID-16).
		Unsigned: true,
		Created: func(platformID string) {
			created.add(platformID)
			s.d.Sent.Add(send.ChatID, platformID)
		},
	}
	timeout := s.d.AttemptTimeout
	if d.file != nil {
		out.Files = []OutFile{outFile(d.file)}
		timeout = FileAttemptTimeout(s.d.FileAttemptTimeout, d.file.Size)
	}
	if d.react == nil {
		if send.Typing || row.ConnectorTyping {
			s.d.Presence.Active(ctx, send.ConnectorID) // TP-03a: shown online while it writes
		}
		if send.Typing {
			s.typing(ctx, send.ConnectorID, typingOf(row.ChatExternalID, send.Text, d.file))
		}
	}
	sendCtx, cancel := context.WithTimeout(ctx, timeout)
	var platformID string
	if d.react != nil {
		err = s.d.Transport.React(sendCtx, send.ConnectorID, Reaction{
			ChatID: row.ChatExternalID, TargetID: d.react.TargetID, TargetSenderID: d.react.TargetSenderID,
			TargetFromMe: d.react.TargetFromSelf, Emoji: d.react.Emoji, MessageID: send.ID,
			CreatedAt: out.CreatedAt, Created: out.Created,
		})
		platformID = created.first()
	} else {
		platformID, err = s.d.Transport.Send(sendCtx, send.ConnectorID, out)
	}
	timedOut := errors.Is(sendCtx.Err(), context.DeadlineExceeded)
	cancel()

	if err == nil {
		s.d.Sent.Add(send.ChatID, platformID)
		err = s.d.Store.WithTx(rec, func(q *db.Queries) error {
			if err := q.MarkPlatformSendSent(rec, db.MarkPlatformSendSentParams{ExternalID: platformID, UpdatedAt: s.d.Now().UnixMilli(), ID: id}); err != nil {
				return err
			}
			if d.react != nil { // a reaction is no message anyone quotes
				return nil
			}
			// The later messages of the send (a file after its caption, the parts of a long text), which
			// a quote may name too (QC-01).
			for _, part := range created.all() {
				if part == platformID || part == "" {
					continue
				}
				if err := q.InsertPlatformSendPart(rec, db.InsertPlatformSendPartParams{SendID: id, ChatID: send.ChatID, ExternalID: part}); err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil {
			s.keep(rec, send, row.ConnectorKind, platformID, d)
			s.watch(rec, send, platformID, created.all(), d)
		}
		return dto.PlatformSendResult{ID: id, Status: dto.PlatformSendStatusSent}, err
	}
	reason := err.Error()
	if timedOut {
		reason = fmt.Sprintf("the platform did not answer within %s", timeout)
		if d.file != nil {
			reason += "; the file may or may not have arrived"
		}
	}
	if d.file != nil && send.Text != "" && created.count() > 0 && !timedOut {
		reason += "; the caption was sent, the file was not"
	}
	return s.fail(rec, send, int(send.Attempts)+1, reason, send.Once)
}

// typing shows the activity before an attempt and returns once it has been shown (TP-01a). It never fails
// the send: a platform without typing waits for nothing, and a failure (which the Manager logs) is passed.
func (s *Sends) typing(ctx context.Context, connectorID string, t Typing) {
	ctx, cancel := context.WithTimeout(ctx, t.Duration+typingSlack)
	defer cancel()
	_ = s.d.Transport.Typing(ctx, connectorID, t)
}

// createdIDs collects the platform ids of the messages one attempt created, as the connector reports
// them.
type createdIDs struct {
	mu  sync.Mutex
	ids []string
}

func (c *createdIDs) add(id string) {
	c.mu.Lock()
	c.ids = append(c.ids, id)
	c.mu.Unlock()
}

func (c *createdIDs) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.ids)
}

// all is the ids of the messages created, in the order they were reported.
func (c *createdIDs) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.ids...)
}

// first is the id of the first message created, "" when none was reported.
func (c *createdIDs) first() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.ids) == 0 {
		return ""
	}
	return c.ids[0]
}

// outFile is the file of a send as a connector reads it: a stream from where the request left it, as
// often as the connector asks.
func outFile(f *SendFile) OutFile {
	mime := f.Mime
	if mime == "" {
		mime = "application/octet-stream"
	}
	return OutFile{Name: f.Name, Mime: mime, Size: f.Size, Open: f.Open, AsDocument: f.AsDocument}
}

// fail records that attempt number n did not send the message: the send waits for the next attempt
// after the backoff, or is failed (and its text deleted) when it was the last one or retrying cannot
// help (CID-18). The reason comes from the connector, which redacts its secrets; it is stored and
// shown to the AI, and never logged.
func (s *Sends) fail(ctx context.Context, send db.PlatformSend, n int, reason string, final bool) (dto.PlatformSendResult, error) {
	reason = shorten(reason, maxSendError)
	now := s.d.Now()
	status := dto.PlatformSendStatusPending
	if final || n >= maxSendAttempts {
		status = dto.PlatformSendStatusFailed
	}
	err := s.d.Store.WithTx(ctx, func(q *db.Queries) error {
		if status == dto.PlatformSendStatusFailed {
			return q.MarkPlatformSendFailed(ctx, db.MarkPlatformSendFailedParams{Attempts: int64(n), LastError: reason, UpdatedAt: now.UnixMilli(), ID: send.ID})
		}
		return q.MarkPlatformSendRetry(ctx, db.MarkPlatformSendRetryParams{
			Attempts: int64(n), NextAttemptAt: now.Add(sendBackoff(n)).UnixMilli(), LastError: reason, UpdatedAt: now.UnixMilli(), ID: send.ID,
		})
	})
	s.d.Logger.Warn("connectors: platform send failed", "send_id", send.ID, "connector_id", send.ConnectorID, "attempt", n, "status", status)
	return dto.PlatformSendResult{ID: send.ID, Status: status, Error: reason}, err
}

// shorten cuts s to at most n bytes without splitting a UTF-8 sequence.
func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Running reports whether Run finished its start-up pass and is waiting for work.
func (s *Sends) Running() bool { return s.running.Load() }

// Recover makes the sends a previous process left in flight due again, except those attempted once
// (a file is not kept, CID-32), which it fails. It runs once: the app calls it before the server accepts
// requests, so a send started by a request is never taken for one a previous process left behind and
// sent twice; Run calls it too, for a Sends started on its own.
func (s *Sends) Recover(ctx context.Context) error {
	if s.recovered.Load() {
		return nil
	}
	var ids []string
	err := s.d.Store.WithTx(ctx, func(q *db.Queries) (err error) {
		now := s.d.Now().UnixMilli()
		ids, err = q.RequeueSendingPlatformSends(ctx, now)
		if err != nil {
			return err
		}
		// A file is not kept: the send that was sending one cannot be sent again (CID-32).
		_, err = q.FailSendingOncePlatformSends(ctx, db.FailSendingOncePlatformSendsParams{LastError: interruptedFile, UpdatedAt: now})
		return err
	})
	if err != nil {
		return err
	}
	s.recovered.Store(true)
	if len(ids) > 0 {
		s.d.Logger.Info("connectors: requeued interrupted platform sends", "count", len(ids))
	}
	return nil
}

// Run makes the sends a previous process left in flight due again (Recover), sends everything that is due and
// then keeps sending every poll interval until ctx is done (CID-18).
func (s *Sends) Run(ctx context.Context) error {
	defer s.running.Store(false)
	if err := s.Recover(ctx); err != nil {
		return err
	}
	s.flushLogged(ctx)
	s.running.Store(true)

	ticker := time.NewTicker(s.d.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		s.flushLogged(ctx)
		s.d.Presence.Sweep(ctx)
	}
}

func (s *Sends) flushLogged(ctx context.Context) {
	if err := s.Flush(ctx); err != nil && ctx.Err() == nil {
		s.d.Logger.Error("connectors: platform sends flush failed", "err", err)
	}
}

// Flush retries every send that is due now and returns when none is left that may go out. Only the oldest
// unfinished send of a chat is retried, and the next one of the chat once it went out, so that the messages
// of a chat go out in order; the chats are retried at the same time, each in its lane, so that a chat that
// types or waits for the platform does not hold up the others (TP-02b).
func (s *Sends) Flush(ctx context.Context) error {
	for {
		due, err := s.d.Store.R().ListDuePlatformSends(ctx, db.ListDuePlatformSendsParams{Now: s.d.Now().UnixMilli(), Limit: sendBatch})
		if err != nil {
			return err
		}
		var (
			wg      sync.WaitGroup
			mu      sync.Mutex
			first   error
			started int
		)
		for _, row := range due { // one per chat
			t, err := s.claim(ctx, row)
			if err != nil {
				return err
			}
			if t == nil {
				continue
			}
			started++
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := s.drain(ctx, row.ID, row.ChatID, t); err != nil {
					mu.Lock()
					first = cmp.Or(first, err)
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		switch {
		case first != nil:
			return first
		case ctx.Err() != nil:
			return ctx.Err()
		case started == 0: // every send attempted is now sent, failed or waiting for a later retry
			return nil
		}
	}
}

// drain attempts the claimed send in its turn, then the chat's next due send, and so on, until the chat
// has none due.
func (s *Sends) drain(ctx context.Context, id, chatID string, t *turn) error {
	for {
		t.wait()
		_, err := s.attempt(ctx, id, delivery{})
		t.release()
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		next, err := s.d.Store.R().NextDuePlatformSendOfChat(ctx, db.NextDuePlatformSendOfChatParams{ChatID: chatID, Now: s.d.Now().UnixMilli()})
		if err != nil || len(next) == 0 {
			return err
		}
		if t, err = s.claim(ctx, next[0]); err != nil || t == nil {
			return err
		}
		id = next[0].ID
	}
}

// claim takes a due send for a retry and its place in its chat's lane; nil when another pass took it, or
// it went with its connection, chat or AI meanwhile.
func (s *Sends) claim(ctx context.Context, row db.PlatformSend) (*turn, error) {
	s.order.Lock()
	defer s.order.Unlock()
	var claimed int64
	err := s.d.Store.WithTx(ctx, func(q *db.Queries) (err error) {
		claimed, err = q.ClaimPlatformSend(ctx, db.ClaimPlatformSendParams{UpdatedAt: s.d.Now().UnixMilli(), ID: row.ID})
		return err
	})
	if err != nil || claimed == 0 {
		return nil, err
	}
	return s.lanes.join(row.ChatID), nil
}

// Purge deletes the finished sends (sent or failed) whose last change is SendRetention old or older,
// in bounded batches, and returns how many it removed. Sends still waiting or in flight stay,
// whatever their age. The daily retention job runs it.
func (s *Sends) Purge(ctx context.Context) (int64, error) {
	cutoff := s.d.Now().Add(-SendRetention).UnixMilli()
	var total int64
	for {
		var n int64
		err := s.d.Store.WithTx(ctx, func(q *db.Queries) (err error) {
			n, err = q.DeleteFinishedPlatformSends(ctx, db.DeleteFinishedPlatformSendsParams{Cutoff: cutoff, Limit: purgeBatch})
			return err
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < purgeBatch {
			return total, nil
		}
	}
}
