package connectors

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wnexous/partyline/internal/api/dto"
	"github.com/wnexous/partyline/internal/attachments"
	"github.com/wnexous/partyline/internal/connectors/safehttp"
	"github.com/wnexous/partyline/internal/events"
	"github.com/wnexous/partyline/internal/identities"
	"github.com/wnexous/partyline/internal/platform"
	"github.com/wnexous/partyline/internal/store"
	"github.com/wnexous/partyline/internal/store/db"
)

// TruncatedMarker ends inbound text that was cut to the message limit (CON-14).
const TruncatedMarker = "…[truncated]"

// pairingCommand matches "!link CODE" and "/link CODE" (IDN-02), case-insensitively.
var pairingCommand = regexp.MustCompile(`(?i)^\s*[!/]link\s+([A-Z2-9]{6})\s*$`)

// Trust tells whether the identity instructs the AI (its host or an instructor) (SR2-07, AD-018);
// orgs.Authz is one.
type Trust interface {
	Trusts(ctx context.Context, managerIID, agentID string) (bool, error)
}

// PipelineDeps are the collaborators of the inbound Pipeline.
type PipelineDeps struct {
	Store      *store.Store
	Bus        *events.Bus
	Blobs      *attachments.Store
	Identities *identities.Service
	// Trust decides which senders are trusted: the user a sender resolves to must instruct the operator AI
	// - be its host or an instructor (SR2-07). Without it no message is trusted (optional).
	Trust Trust
	// Queue takes the messages that pass the connection's filters, for the AI that operates it
	// (AD-015).
	Queue *platform.Queue
	// History keeps the messages of the chats of a connection whose retention is on (CH-02); nil keeps
	// nothing.
	History *platform.History
	// Sent remembers what Partyline sent, to tell its echoes from what was typed on the account
	// (CID-14); nil remembers nothing, and only the recorded ids of the sends then tell them apart.
	Sent *SentIDs
	// Wait sleeps for d or until ctx is done; defaults to a timer. Tests pass a fake clock's.
	Wait func(ctx context.Context, d time.Duration) error
	// MaxFileBytes bounds stored media (CON-11): the largest file (PARTYLINE_MAX_FILE_MB), since media
	// stream to disk (LF-04).
	MaxFileBytes int64
	// FreeSpace reports the free bytes of the blob store's disk and whether they are known, and
	// ReserveBytes what a media must leave free (PARTYLINE_DISK_RESERVE_MB, LF-07): a media whose
	// declared size would leave less is not downloaded, and a download stops when the disk gets
	// there, whatever the size declared, checked every SpaceCheckBytes (64 MB by default) it wrote.
	// Nil checks nothing.
	FreeSpace       func() (int64, bool)
	ReserveBytes    int64
	SpaceCheckBytes int64
	Logger          *slog.Logger
	// Now returns the current time; defaults to time.Now.
	Now func() time.Time
}

// Pipeline turns messages received by connectors into items of their operator's platform queue.
type Pipeline struct {
	d PipelineDeps
}

// NewPipeline returns a Pipeline.
func NewPipeline(d PipelineDeps) *Pipeline {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Wait == nil {
		d.Wait = sleep
	}
	return &Pipeline{d: d}
}

// Handle processes one received message (AD-015, design "Inbound"):
//
//  1. a pairing command links the sender on this connector and stops (IDN-02, IDN-03, IDN-05);
//  2. the chat is recorded, which keeps only its id, title and kind (CON-07);
//  3. a connection nobody operates drops the message (CID-02);
//  4. a message of the connection's own account is dropped when it is the echo of a Partyline
//     send, and otherwise goes on as the operator's own typing, from_self and never trusted
//     (CID-14);
//  5. the connection's deliver setting drops the chats it excludes;
//  6. mentions-only drops a group message that neither mentions the account nor replies to a
//     message Partyline sent (CID-12);
//  7. the sender is resolved to a user who manages the operator or not (CID-13, SR2-07), the media
//     are stored as blobs and the message is queued for the operator, once (CID-26).
//
// WHILE the connection keeps its chat history, a message of a chat the deliver setting takes is also
// kept there, delivered or not (mentions-only decides what wakes the AI, not what the chat said), and
// an edit, a delete or a reaction changes the message it targets (CH-02). The history never changes
// what is delivered (CH-04), and a message of the chat's past the AI asked for (Backfill) is kept only
// (CH-08).
//
// Nothing becomes a message of a conversation, a person or a DM (CID-07). Failures are logged
// without message content.
func (p *Pipeline) Handle(ctx context.Context, src Source, m Inbound) {
	if err := p.handle(ctx, src, m); err != nil && ctx.Err() == nil {
		p.d.Logger.Error("connectors: inbound message failed", "connector_id", src.ConnectorID, "err", err)
	}
}

func (p *Pipeline) handle(ctx context.Context, src Source, m Inbound) error {
	if m.ChatID == "" {
		return nil
	}
	if match := pairingCommand.FindStringSubmatch(m.Text); match != nil {
		if m.FromSelf || m.Backfill { // the account's own message, or one of the past, is no pairing command
			return nil
		}
		return p.pair(ctx, src, m, match[1])
	}
	if m.Backfill {
		return p.backfill(ctx, src, m)
	}
	at := m.At
	if at.IsZero() {
		at = p.d.Now()
	}
	chat, err := UpsertChat(ctx, p.d.Store, p.d.Bus, src.ConnectorID, ChatInfo{ID: m.ChatID, Title: m.ChatTitle, Kind: m.ChatKind}, at, p.d.Now())
	if err != nil || (strings.TrimSpace(m.Text) == "" && len(m.Media) == 0) {
		return err
	}
	conn, err := p.d.Store.R().GetConnector(ctx, src.ConnectorID)
	if err != nil || !conn.OperatorIid.Valid {
		return err
	}
	if m.FromSelf {
		if echo, err := p.settle(ctx, chat.ID, m.MessageID); err != nil || echo {
			return err
		}
	}
	if !delivers(dto.ConnectorDeliver(conn.Deliver), chat.Kind) {
		return nil
	}
	keep := p.keeps(conn)
	if keep && folds(m.Kind) {
		p.fold(ctx, src, chat, m) // CH-02: the target changes; the event is still delivered as before
		keep = false
	}
	if conn.GroupsMentionsOnly && isGroup(chat.Kind) && !m.MentionsAccount {
		replies, err := p.repliesToAccount(ctx, chat.ID, m.ReplyToID)
		if err != nil {
			return err
		}
		if !replies {
			if keep { // not for the AI now, but part of the chat it may read later (CH-02)
				p.keep(ctx, src, conn, chat, m, "", nil)
			}
			return nil
		}
	}
	item, d, err := p.enqueue(ctx, src, conn, chat, m)
	if err != nil || item == "" || !keep {
		return err
	}
	p.keep(ctx, src, conn, chat, m, item, d)
	return nil
}

// pair links the sender to the user whose pairing code the message carries (IDN-02, IDN-03). Through a
// kind whose callers choose the sender ids freely, only the code of an admin of the connection's
// organization links (IDN-05, AD-016), and a connection without an organization links nothing.
func (p *Pipeline) pair(ctx context.Context, src Source, m Inbound, code string) error {
	adminsOf := ""
	if src.LinkAdminsOnly {
		conn, err := p.d.Store.R().GetConnector(ctx, src.ConnectorID)
		if err != nil || !conn.OrgID.Valid {
			return err
		}
		adminsOf = conn.OrgID.String
	}
	_, _, err := p.d.Identities.Link(ctx, code, identities.Account{
		ConnectorID: src.ConnectorID, ConnectorKind: src.Kind, SenderID: m.SenderID, AltID: m.SenderAltID, Display: m.SenderName,
	}, adminsOf)
	return err
}

// delivers tells whether the deliver setting takes a chat of the kind: dms take direct chats,
// groups take group and channel chats, all takes every chat, also one of unknown kind.
func delivers(deliver dto.ConnectorDeliver, kind string) bool {
	switch deliver {
	case dto.ConnectorDeliverAll:
		return true
	case dto.ConnectorDeliverDMs:
		return kind == string(dto.ChatKindDM)
	case dto.ConnectorDeliverGroups:
		return isGroup(kind)
	default:
		return false
	}
}

// isGroup tells whether a chat kind is a group chat: a group or a channel.
func isGroup(kind string) bool {
	return kind == string(dto.ChatKindGroup) || kind == string(dto.ChatKindChannel)
}

// repliesToAccount tells whether a message answers one that Partyline sent to the chat through
// the connection: the replied platform id is one of its sends (CID-12). The sends it remembers
// are those of the last minutes and those the AI's sends recorded.
func (p *Pipeline) repliesToAccount(ctx context.Context, chatID, replyToID string) (bool, error) {
	return p.sentByPartyline(ctx, chatID, replyToID)
}

// enqueue stores the media as blobs and queues the message for the connection's operator, once
// (CID-26): a repeat downloads nothing and queues nothing. The sender is trusted only when it is a
// verified account, on this connector, of a user who instructs the operator (its host or an instructor),
// never the account's own typing (CID-13, CID-14, SR2-07). That is decided now and stored with the
// event: a later change of the chart does not change the events already queued (AD-018). It returns the
// queued item's id with what it decided, empty when nothing was queued.
func (p *Pipeline) enqueue(ctx context.Context, src Source, conn db.Connector, chat db.Chat, m Inbound) (string, *decided, error) {
	operator, err := p.d.Store.R().GetAgent(ctx, conn.OperatorIid.String)
	if errors.Is(err, sql.ErrNoRows) { // the operator was deleted meanwhile: nobody to deliver to
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if repeat, err := p.d.Queue.Has(ctx, src.ConnectorID, chat.ID, m.MessageID); err != nil || repeat {
		return "", nil, err
	}
	d, err := p.decide(ctx, src, operator.ID, chat, m)
	if err != nil {
		return "", nil, err
	}
	files := p.saveMedia(ctx, src, m.Media)
	// ReceivedAt is when partyline got the message, not the platform's timestamp: a message
	// synced late with an old timestamp still waits 7 days for its AI (CID-10).
	id, _, err := p.d.Queue.Enqueue(ctx, platform.Item{
		AgentID: conn.OperatorIid.String, ConnectorID: src.ConnectorID, ChatID: chat.ID, ExternalID: m.MessageID,
		SenderID: m.SenderID, SenderName: m.SenderName, Trusted: d.trusted, FromSelf: m.FromSelf,
		Kind: d.kind, Text: truncate(m.Text), ReceivedAt: p.d.Now(), Attachments: files,
		ReplyTo: d.q.replyTo, Quoted: d.q.preview, QuotedFromSelf: d.q.fromSelf,
	})
	return id, &d, err
}

// decided is what the pipeline tells of a message besides what the platform said: whether its sender
// is trusted, its kind and the message it quotes.
type decided struct {
	trusted bool
	kind    dto.MessageKind
	q       quoted
}

// decide resolves the trust of the sender for the operator (CID-13), the kind and the quote (QC-01).
func (p *Pipeline) decide(ctx context.Context, src Source, operatorID string, chat db.Chat, m Inbound) (decided, error) {
	d := decided{kind: dto.MessageKind(m.Kind)}
	if d.kind == "" {
		d.kind = dto.MessageKindText
	}
	if !m.FromSelf {
		var err error
		if d.trusted, err = p.trusted(ctx, src, operatorID, m); err != nil {
			return d, err
		}
	}
	d.q = p.quote(ctx, src, chat, m.Quote)
	return d, nil
}

// quoted is what the AI is told of the message an inbound message quotes.
type quoted struct {
	replyTo  string
	preview  string
	fromSelf bool
}

// quote tells what Partyline knows of the quoted message (QC-01..QC-04): reply_to is the id of the
// AI's send that created it or of the earlier item of the chat that the platform knows by its id,
// the preview comes from the platform event, and it is the account's own when the platform says so,
// when Partyline sent it, or when it was an item of the account itself. A lookup that fails is
// logged and leaves reply_to out: a quote never stops nor delays the delivery.
func (p *Pipeline) quote(ctx context.Context, src Source, chat db.Chat, q *Quote) quoted {
	if q == nil {
		return quoted{}
	}
	out := quoted{preview: q.Preview, fromSelf: q.FromSelf}
	if q.ID == "" {
		return out
	}
	if p.d.Sent.Has(chat.ID, q.ID) {
		out.fromSelf = true
	}
	send, err := p.sendOf(ctx, chat.ID, q.ID)
	if err != nil {
		p.d.Logger.Warn("connectors: quoted message lookup failed", "connector_id", src.ConnectorID, "err", err)
		return out
	}
	if send != "" {
		out.replyTo, out.fromSelf = send, true
		return out
	}
	item, err := p.d.Store.R().FindChatPlatformItemByExternalID(ctx, db.FindChatPlatformItemByExternalIDParams{
		ConnectorID: src.ConnectorID, ChatID: chat.ID, ExternalID: q.ID,
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		p.d.Logger.Warn("connectors: quoted message lookup failed", "connector_id", src.ConnectorID, "err", err)
	default:
		out.replyTo, out.fromSelf = item.ID, out.fromSelf || item.FromSelf
		return out
	}
	if p.d.History == nil {
		return out
	}
	// The chat's history knows messages the queue let go, and those never delivered (CH-02).
	if id, _, found, err := p.d.History.Find(ctx, src.ConnectorID, chat.ID, q.ID); err != nil {
		p.d.Logger.Warn("connectors: quoted message lookup failed", "connector_id", src.ConnectorID, "err", err)
	} else if found {
		out.replyTo = id
	}
	return out
}

// trusted tells whether the sender resolves, through this connector (AD-008), to a user who instructs
// the operator AI: its host or an instructor (CID-13, SR2-07).
func (p *Pipeline) trusted(ctx context.Context, src Source, operatorID string, m Inbound) (bool, error) {
	user, err := p.d.Identities.ResolveSender(ctx, src.ConnectorID, m.SenderID, m.SenderAltID)
	if err != nil || user == "" || p.d.Trust == nil {
		return false, err
	}
	return p.d.Trust.Trusts(ctx, user, operatorID)
}

// truncate cuts text longer than the message limit (dto.MaxTextLength code points) to that
// limit, ending it with TruncatedMarker (CON-14).
func truncate(text string) string {
	if utf8.RuneCountInString(text) <= dto.MaxTextLength {
		return text
	}
	keep := dto.MaxTextLength - utf8.RuneCountInString(TruncatedMarker)
	return string([]rune(text)[:keep]) + TruncatedMarker
}

// saveMedia stores each media once in the blob store (CON-11), streamed. Media over the largest file
// becomes a too_large record without a file; a failed download becomes unavailable, after
// MediaRetryDelays more attempts when it failed on the way (a timeout, a reset).
func (p *Pipeline) saveMedia(ctx context.Context, src Source, media []Media) []platform.Attachment {
	files := make([]platform.Attachment, 0, len(media))
	limit := p.d.MaxFileBytes
	for _, md := range media {
		f := platform.Attachment{Name: md.Name, Mime: md.Mime, Size: md.Size}
		if f.Name == "" {
			f.Name = "file"
		}
		if f.Mime == "" {
			f.Mime = "application/octet-stream"
		}
		if md.Size > limit {
			f.Status = dto.AttachmentStatusTooLarge
			files = append(files, f)
			continue
		}
		if !p.roomFor(md.Size) {
			p.d.Logger.Warn("connectors: media not downloaded: not enough free disk space", "connector_id", src.ConnectorID, "size", md.Size)
			f.Status = dto.AttachmentStatusUnavailable
			files = append(files, f)
			continue
		}
		sha, size, err := p.download(ctx, md, limit)
		for _, wait := range MediaRetryDelays {
			if !transient(err) || ctx.Err() != nil {
				break
			}
			p.d.Logger.Info("connectors: media download failed, trying again", "connector_id", src.ConnectorID, "err", err, "in", wait)
			if p.d.Wait(ctx, wait) != nil {
				break
			}
			sha, size, err = p.download(ctx, md, limit)
		}
		switch {
		case errors.Is(err, attachments.ErrTooLarge), errors.Is(err, safehttp.ErrResponseTooLarge), errors.Is(err, ErrMediaTooLarge):
			f.Status = dto.AttachmentStatusTooLarge // over the limit, or cut off by the client cap
		case errors.Is(err, errNoDiskSpace):
			p.d.Logger.Warn("connectors: media download stopped: not enough free disk space", "connector_id", src.ConnectorID)
			f.Status = dto.AttachmentStatusUnavailable
		case err != nil:
			p.d.Logger.Warn("connectors: media download failed", "connector_id", src.ConnectorID, "err", err)
			f.Status = dto.AttachmentStatusUnavailable
		default:
			f.SHA256, f.Size, f.Status = sha, size, dto.AttachmentStatusStored
		}
		files = append(files, f)
	}
	return files
}

// roomFor tells whether the disk keeps the reserve free after a media of the declared size (LF-07),
// 0 for one of unknown size; a disk whose free space is unknown lets it through. The size is the
// sender's word: the download checks again as it writes.
func (p *Pipeline) roomFor(size int64) bool {
	if p.d.FreeSpace == nil {
		return true
	}
	free, ok := p.d.FreeSpace()
	return !ok || free-max(size, 0) >= p.d.ReserveBytes
}

// ErrMediaTooLarge is a media a connector refuses to download: over the limit of its platform's
// setting. The pipeline records it too_large.
var ErrMediaTooLarge = errors.New("media over the connection's limit")

// errNoDiskSpace stops a download that would leave the disk with less than the reserve free.
var errNoDiskSpace = errors.New("not enough free disk space")

// defaultSpaceCheck is how many bytes a download writes between two looks at the free space.
const defaultSpaceCheck = 64 << 20

// spaceReader fails with errNoDiskSpace once the disk keeps less than the reserve free, looked at every
// check bytes read (that is, about to be written): concurrent downloads see each other's bytes.
type spaceReader struct {
	r       io.Reader
	p       *Pipeline
	check   int64
	pending int64
}

func (s *spaceReader) Read(b []byte) (int, error) {
	if s.pending >= s.check {
		s.pending = 0
		if !s.p.roomFor(s.check) {
			return 0, errNoDiskSpace
		}
	}
	n, err := s.r.Read(b[:min(int64(len(b)), s.check)])
	s.pending += int64(n)
	return n, err
}

func (p *Pipeline) download(ctx context.Context, md Media, limit int64) (string, int64, error) {
	if md.Open == nil {
		return "", 0, errors.New("media without content")
	}
	r, err := md.Open(ctx)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = r.Close() }()
	var body io.Reader = r
	if p.d.FreeSpace != nil {
		check := p.d.SpaceCheckBytes
		if check <= 0 {
			check = defaultSpaceCheck
		}
		body = &spaceReader{r: r, p: p, check: check}
	}
	return p.d.Blobs.Put(body, limit)
}

// MigrateChat changes a chat's platform id from oldID to newID, keeping the chat record
// and therefore its rooms (TG-01 edge case: group upgraded to a supergroup). Nothing changes
// when oldID is unknown or newID is already a chat of the connector.
func (p *Pipeline) MigrateChat(ctx context.Context, src Source, oldID, newID string) {
	if oldID == "" || newID == "" || oldID == newID {
		return
	}
	var n int64
	err := p.d.Store.WithTx(ctx, func(q *db.Queries) error {
		var err error
		n, err = q.MigrateChatExternalID(ctx, db.MigrateChatExternalIDParams{
			NewExternalID: newID, ConnectorID: src.ConnectorID, OldExternalID: oldID,
		})
		return err
	})
	if err != nil {
		p.d.Logger.Error("connectors: chat migration failed", "connector_id", src.ConnectorID, "err", err)
		return
	}
	if n == 0 {
		return
	}
	chat, err := p.d.Store.R().GetChatByExternalID(ctx, db.GetChatByExternalIDParams{ConnectorID: src.ConnectorID, ExternalID: newID})
	if err == nil {
		p.d.Bus.Publish(events.ChatDiscovered{ConnectorID: src.ConnectorID, ChatID: chat.ID})
	}
}

// UpsertChat records a chat of a connector (title and kind are kept when given empty) and
// publishes ChatDiscovered when it is new or its title or kind changed. seen, when not
// zero, becomes its last_seen_at.
func UpsertChat(ctx context.Context, st *store.Store, bus *events.Bus, connectorID string, info ChatInfo, seen, now time.Time) (db.Chat, error) {
	var chat db.Chat
	changed := false
	err := st.WithTx(ctx, func(q *db.Queries) error {
		before, err := q.GetChatByExternalID(ctx, db.GetChatByExternalIDParams{ConnectorID: connectorID, ExternalID: info.ID})
		isNew := errors.Is(err, sql.ErrNoRows)
		if err != nil && !isNew {
			return err
		}
		lastSeen := sql.NullInt64{}
		if !seen.IsZero() {
			lastSeen = sql.NullInt64{Int64: seen.UnixMilli(), Valid: true}
		}
		chat, err = q.UpsertChat(ctx, db.UpsertChatParams{
			ID: store.NewID(), ConnectorID: connectorID, ExternalID: info.ID, Title: info.Title, Kind: info.Kind,
			LastSeenAt: lastSeen, CreatedAt: now.UnixMilli(),
		})
		changed = isNew || chat.Title != before.Title || chat.Kind != before.Kind
		return err
	})
	if err != nil {
		return db.Chat{}, err
	}
	if changed {
		bus.Publish(events.ChatDiscovered{ConnectorID: connectorID, ChatID: chat.ID})
	}
	return chat, nil
}
