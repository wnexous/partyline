// Package app wires the store, services, event bus and HTTP API into one application.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wnexous/partyline/internal/access"
	"github.com/wnexous/partyline/internal/agents"
	"github.com/wnexous/partyline/internal/api"
	"github.com/wnexous/partyline/internal/api/dto"
	"github.com/wnexous/partyline/internal/attachments"
	"github.com/wnexous/partyline/internal/audit"
	"github.com/wnexous/partyline/internal/authn"
	"github.com/wnexous/partyline/internal/config"
	"github.com/wnexous/partyline/internal/connectors"
	"github.com/wnexous/partyline/internal/connectors/discord"
	"github.com/wnexous/partyline/internal/connectors/telegram"
	"github.com/wnexous/partyline/internal/connectors/webhook"
	"github.com/wnexous/partyline/internal/connectors/whatsapp"
	"github.com/wnexous/partyline/internal/conversations"
	"github.com/wnexous/partyline/internal/delivery"
	"github.com/wnexous/partyline/internal/devices"
	"github.com/wnexous/partyline/internal/diskspace"
	"github.com/wnexous/partyline/internal/events"
	"github.com/wnexous/partyline/internal/identities"
	"github.com/wnexous/partyline/internal/intelligences"
	"github.com/wnexous/partyline/internal/live"
	"github.com/wnexous/partyline/internal/orgs"
	"github.com/wnexous/partyline/internal/platform"
	"github.com/wnexous/partyline/internal/rooms"
	"github.com/wnexous/partyline/internal/schedules"
	"github.com/wnexous/partyline/internal/secrets"
	"github.com/wnexous/partyline/internal/settings"
	"github.com/wnexous/partyline/internal/store"
	"github.com/wnexous/partyline/internal/store/db"
	"github.com/wnexous/partyline/internal/transcribe"
	"github.com/wnexous/partyline/internal/uploads"
	"github.com/wnexous/partyline/internal/users"
	"github.com/wnexous/partyline/internal/webpush"
	"github.com/wnexous/partyline/internal/webui"
)

// DatabaseFile is the SQLite file name inside the data directory.
const DatabaseFile = "partyline.db"

// BlobsDir is the attachment blob directory inside the data directory.
const BlobsDir = "blobs"

// UploadsDir holds the temporary files of upload sessions inside the data directory (LF-03).
const UploadsDir = "uploads"

// Options tune an App; zero values use the defaults.
type Options struct {
	// Logger receives the application logs; defaults to slog.Default().
	Logger *slog.Logger
	// Now returns the current time; defaults to time.Now. Tests inject a fake clock.
	Now func() time.Time
	// LiveSessionCheck is how often live sockets re-check their session; defaults to
	// live.DefaultSessionCheckInterval. Tests shorten it.
	LiveSessionCheck time.Duration
	// DisableOutbox keeps the worker that retries the sends of AIs through their connections
	// from running, so a send that failed stays pending (tests that inspect them).
	DisableOutbox bool
	// DisablePush keeps the Web Push notifier from running, so a test that drives its own
	// notifier does not get a second one (PUSH-14). The notifier is built either way; only
	// Start skips it.
	DisablePush bool
	// PushQueueSize is how many push jobs wait for a worker; zero means 256. Tests lower it to
	// fill the queue and see the test route answer 503 (PUSH-27).
	PushQueueSize int
	// ConnectorKinds are the supported connector kinds; nil means BuiltinKinds().
	ConnectorKinds []connectors.Kind
	// Version is the build version, sent by connectors as User-Agent "partyline/<version>".
	Version string
	// InboundWait sleeps while the inbound pipeline holds an own-account message back until a
	// send to its chat finishes (ACC-05); nil sleeps for real. Tests advance their clock with it.
	InboundWait func(ctx context.Context, d time.Duration) error
	// ConnectorWait sleeps while the connectors' supervisor backs off before it restarts a failed
	// connector (CON-06); nil sleeps for real. Tests that make a connector crash pass a wait that
	// does not take seconds.
	ConnectorWait func(ctx context.Context, d time.Duration) error
	// TranscriptHold is how long the agent dispatcher holds a voice message for its transcript
	// (TR-03), and the platform feed a platform voice note (TR-04); zero means
	// delivery.DefaultTranscriptHold. Tests shorten it.
	TranscriptHold time.Duration
	// SecretTimeout is how long a given secret waits for its session's acknowledgement (SR-06); zero
	// means agents.DefaultSecretTimeout. Tests shorten it.
	SecretTimeout time.Duration
	// TranscribeWait sleeps between the attempts of a transcription (TR-08); nil sleeps for real.
	TranscribeWait func(ctx context.Context, d time.Duration) error
	// FreeSpace reports the free bytes of the data disk for the upload sessions' check (LF-07); nil
	// asks the filesystem. Tests fake a full disk with it.
	FreeSpace func(dir string) (int64, bool)
}

// BuiltinKinds returns the connector kinds shipped with Partyline. A new platform adds its
// registration line here (AD-007).
func BuiltinKinds() []connectors.Kind {
	return BuiltinKindsFor(&config.Config{})
}

// BuiltinKindsFor is BuiltinKinds with the settings of cfg (PARTYLINE_WHATSAPP_MAX_FILE_MB and
// PARTYLINE_WHATSAPP_LINK_FILES_MB).
func BuiltinKindsFor(cfg *config.Config) []connectors.Kind {
	return []connectors.Kind{
		whatsapp.KindWithLimits(cfg.WhatsAppMaxFileBytes, cfg.WhatsAppLinkFilesBytes),
		telegram.Kind(),
		discord.Kind(),
		webhook.Kind(),
	}
}

// App is one running Partyline instance.
type App struct {
	Config *config.Config
	Logger *slog.Logger
	Store  *store.Store
	Box    *secrets.Box
	// VAPID signs the Web Push requests; it is the instance key from <data dir>/vapid.key. It is
	// nil when the key file is unusable: the push routes answer 503 and the notifier does not run.
	VAPID *webpush.VAPID
	// Push notifies the browsers of the users of a room; it subscribes to the bus in New and
	// runs in Start (PUSH-14).
	Push *webpush.Notifier
	// Alerts notifies the people responsible for a connection when it goes down; it subscribes to
	// the bus in New, seeds its state and runs in Start (ALERT-01, ALERT-10).
	Alerts *webpush.Alerter
	// PushService serves the push routes: the key, the subscriptions and the test notification
	// (PUSH-02, PUSH-03, PUSH-04, PUSH-05, PUSH-15).
	PushService *webpush.Service
	Bus         *events.Bus
	Users       *users.Service
	Access      *access.Authorizer
	// Authz answers the organization questions: membership, the admin permission, who instructs and
	// manages an AI (AD-017, SR2-07). Every service that authorizes through organizations asks it.
	Authz *orgs.Authz
	// Orgs is the organization use cases: organizations, members, invitations and instructors.
	Orgs  *orgs.Service
	Rooms *rooms.Service
	// Settings holds the instance settings an admin changes, such as the attachment retention (RET-01).
	Settings *settings.Service
	// Intelligences serves the profiles of users, AIs and people.
	Intelligences *intelligences.Service
	// Conversations opens direct messages and creates groups.
	Conversations *conversations.Service
	Blobs         *attachments.Store
	// Uploads receives files larger than one request in chunks (LF-03).
	Uploads *uploads.Service
	// Platform is the delivery queue of the messages that arrive on connections (AD-015).
	Platform *platform.Queue
	// History is the chat history of the connections that keep one (CH-01..CH-10).
	History *platform.History
	// Receipts applies the delivery receipts of the platforms that report them (DS-02, DS-03) and
	// notices the AI of a message that stays undelivered (DS-05).
	Receipts *connectors.Receipts
	// Presence tracks connected agents; Agents is the agent registry.
	Presence *agents.Presence
	Agents   *agents.Registry
	// Connectors manages connectors (CRUD); ConnectorManager runs them.
	Connectors       *connectors.Service
	ConnectorManager *connectors.Manager
	// Sends sends what an AI answers through a connection it operates (AD-015).
	Sends *connectors.Sends
	// OutFileLinks serves the one-time links a WhatsApp send offers evolution-go for a large file
	// (LFL-02).
	OutFileLinks *connectors.OutFileLinks
	// Identities links chat accounts to users (pairing codes).
	Identities *identities.Service
	// Devices approves new machines (partyline setup --browser).
	Devices *devices.Service
	// Schedules is the AIs' scheduled heartbeats: their routines, the scheduler and the runs the gateway
	// delivers (HB-01..HB-12).
	Schedules *schedules.Service
	// Gateway serves the agent WebSocket and pushes messages to connected agents.
	Gateway *agents.Gateway
	Live    *live.Hub

	// trust opens the trust of one operation: a message is trusted by an AI when its author is the AI's
	// host or one of its instructors (SR2-07). Every operation reads each AI's links at most once.
	trust delivery.TrustSource

	handler http.Handler
	ready   atomic.Bool
	// sendWorker is whether Start runs the worker that retries the sends of Sends.
	sendWorker bool
	// pushWorker is whether Start runs the Web Push notifier (app.Options.DisablePush).
	pushWorker bool
	// transcriber transcribes voice messages; nil when no service is configured (TR-06).
	transcriber *transcribe.Worker
	// transcriptHold is Options.TranscriptHold.
	transcriptHold time.Duration
	// now is Options.Now, time.Now by default.
	now func() time.Time

	stop context.CancelFunc
	bg   sync.WaitGroup
}

// New builds the application: data directory, secret key, store, services and HTTP handler.
// It does not migrate the database; call Start for that.
func New(cfg *config.Config, opts Options) (*App, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	key, err := secrets.LoadOrCreateKey(cfg)
	if err != nil {
		return nil, fmt.Errorf("secret key: %w", err)
	}
	box, err := secrets.NewBox(key)
	if err != nil {
		return nil, err
	}
	vapid, err := webpush.LoadOrCreateVAPID(cfg.DataDir, box)
	if err != nil {
		// A bad key file must never stop the server: push stays off until it is fixed (PUSH-26).
		opts.Logger.Error("webpush: push is disabled because the VAPID key file is unusable",
			"file", webpush.VAPIDKeyFile, "err", err)
		vapid = nil
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, DatabaseFile), store.WithMigrationBackup(store.MigrationBackupOptions{
		Skip: cfg.SkipMigrationBackup, Keep: cfg.MigrationBackupsKeep, Logger: opts.Logger,
	}))
	if err != nil {
		return nil, err
	}
	bus := events.NewBus()
	presence := agents.NewPresence(st, bus, opts.Now)
	usersSvc, err := users.NewService(st, users.Options{
		Now: opts.Now, Bus: bus,
		Kick: func(ctx context.Context, agentID string) {
			presence.Kick(ctx, agentID, agents.CloseDeleted, agents.ReasonDeleted)
		},
	})
	if err != nil {
		_ = st.Close()
		return nil, err
	}

	blobs, err := attachments.Open(filepath.Join(cfg.DataDir, BlobsDir))
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	uploadSvc, err := uploads.New(uploads.Deps{
		Store: st, Blobs: blobs, Dir: filepath.Join(cfg.DataDir, UploadsDir), MaxFileBytes: cfg.MaxFileBytes,
		MaxRequestBytes: cfg.MaxUploadBytes, ReserveBytes: cfg.DiskReserveBytes, FreeSpace: opts.FreeSpace, Now: opts.Now,
	})
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	authz := orgs.NewAuthz(st)
	az := access.New(st, access.Options{Authz: authz})
	trust := delivery.TrustSource(func() delivery.Trust { return authz.Session() })
	auditLog := audit.New(st, opts.Now)
	var roomsSvc *rooms.Service
	settingsSvc := settings.New(settings.Deps{
		Store: st, Audit: auditLog, AttachmentRetentionDays: cfg.AttachmentRetentionDays, Now: opts.Now,
		// A changed attachment retention applies at once, not at the next daily pass (RET-03).
		Changed: func() { roomsSvc.KickRetention() },
	})
	roomsSvc = rooms.New(rooms.Deps{
		Store: st, Access: az, Bus: bus, Now: opts.Now, Blobs: blobs, Transcribe: cfg.TranscribeURL != "",
		AttachmentRetentionDays: settingsSvc.AttachmentRetentionDays,
		LoopGuard:               delivery.LoopGuard{Off: cfg.LoopGuardOff},
	})
	a := &App{
		Config:        cfg,
		Logger:        opts.Logger,
		Store:         st,
		Box:           box,
		VAPID:         vapid,
		Bus:           bus,
		Users:         usersSvc,
		Access:        az,
		Authz:         authz,
		Orgs:          orgs.NewService(orgs.Deps{Store: st, Authz: authz, Bus: bus, Audit: auditLog, Blobs: blobs, Now: opts.Now}),
		Rooms:         roomsSvc,
		Settings:      settingsSvc,
		Blobs:         blobs,
		Uploads:       uploadSvc,
		Platform:      platform.New(platform.Deps{Store: st, Bus: bus, Now: opts.Now, Transcribe: cfg.TranscribeURL != ""}),
		Intelligences: intelligences.New(intelligences.Deps{Store: st, Access: az, Bus: bus, Blobs: blobs, Online: presence.Online, Now: opts.Now}),
	}
	a.Presence = presence
	a.Agents = agents.NewRegistry(agents.Deps{Store: st, Access: az, Bus: bus, Presence: a.Presence, Audit: auditLog, Logger: opts.Logger, Now: opts.Now})
	a.Conversations = conversations.New(conversations.Deps{
		Store: st, Rooms: a.Rooms, Intelligences: a.Intelligences, Bus: bus, Queue: a.Platform, Access: az, AllowCreate: a.Agents.AllowCreate,
		Online: a.Presence.Online, Now: opts.Now,
		Kick: func(ctx context.Context, agentID string) {
			a.Presence.Kick(ctx, agentID, agents.CloseDeleted, agents.ReasonDeleted)
		},
	})
	a.trust = trust
	a.Schedules = schedules.New(schedules.Deps{
		Store: st, Access: az, Authz: authz, Audit: auditLog, Bus: bus, Logger: opts.Logger, Now: opts.Now,
		PrincipalLive: func(agentID string) bool { _, ok := a.Presence.Live(agentID); return ok },
		Notifier:      managerNotifier{store: st, conversations: a.Conversations},
	})
	a.Gateway = agents.NewGateway(agents.GatewayDeps{
		Store: st, Registry: a.Agents, Presence: a.Presence, Rooms: a.Rooms, Platform: a.Platform, Heartbeats: a.Schedules, Logger: opts.Logger,
		Bus: bus, Sessions: usersSvc, Trust: trust, Authz: authz, TranscriptHold: opts.TranscriptHold, Now: opts.Now,
		SecretTimeout: opts.SecretTimeout,
	})
	kinds := opts.ConnectorKinds
	if kinds == nil {
		kinds = BuiltinKindsFor(cfg)
	}
	a.Identities = identities.New(identities.Deps{Store: st, Bus: bus, Now: opts.Now})
	registry := connectors.NewRegistry(kinds...)
	version := opts.Version
	if version == "" {
		version = "dev"
	}
	sentIDs := connectors.NewSentIDs(opts.Now)
	freeSpace := opts.FreeSpace
	if freeSpace == nil {
		freeSpace = diskspace.Free
	}
	a.History = platform.NewHistory(platform.HistoryDeps{Store: st, Now: opts.Now})
	a.Receipts = connectors.NewReceipts(connectors.ReceiptsDeps{
		Store: st, History: a.History, Kinds: registry, Logger: opts.Logger, Now: opts.Now,
		// DS-05: a notice reaches the AI the way the notices of its connections already do.
		Notify: func(agentID, text string) bool { return a.Gateway.Notice(agentID, dto.RoomRef{}, text) },
	})
	pipeline := connectors.NewPipeline(connectors.PipelineDeps{
		Store: st, Bus: bus, Blobs: blobs, Identities: a.Identities, Trust: authz, Queue: a.Platform, History: a.History,
		Sent: sentIDs, Wait: opts.InboundWait, MaxFileBytes: cfg.MaxFileBytes, Logger: opts.Logger, Now: opts.Now,
		FreeSpace: func() (int64, bool) { return freeSpace(filepath.Join(cfg.DataDir, BlobsDir)) }, ReserveBytes: cfg.DiskReserveBytes,
	})
	fileLinks := connectors.NewFileLinks(box, st, cfg.PublicURL, opts.Now)
	a.OutFileLinks = connectors.NewOutFileLinks(cfg.PublicURL, cfg.AllowPrivateNetworks, cfg.PrivateNetworkAllowlist, opts.Now)
	a.ConnectorManager = connectors.NewManager(connectors.ManagerDeps{
		Store: st, Bus: bus, Box: box, Kinds: registry, Logger: opts.Logger, UserAgent: "partyline/" + version,
		FileURL: fileLinks.URL, OutFileLink: a.OutFileLinks.URL, AllowPrivateNetworks: cfg.AllowPrivateNetworks,
		PrivateAllowlist: cfg.PrivateNetworkAllowlist, MaxMediaBytes: cfg.MaxUploadBytes, MaxFileBytes: cfg.MaxFileBytes,
		Replays: connectors.NewReplays(st),
		Inbound: pipeline.Handle, MigrateChat: pipeline.MigrateChat, Receipt: a.Receipts.Receipt, Wait: opts.ConnectorWait,
	})
	a.Sends = connectors.NewSends(connectors.SendsDeps{
		Store: st, Transport: a.ConnectorManager, Sent: sentIDs, Now: opts.Now, Logger: opts.Logger, History: a.History,
		Receipts: a.Receipts, Kinds: registry, Bus: bus, AllowNewChat: a.Agents.AllowNewChat,
		// TP-03a: the accounts of connections that type are shown online while they send, and offline again
		// after an idle window (the worker sweeps them).
		Presence: connectors.NewPresence(connectors.PresenceDeps{Set: a.ConnectorManager.SetPresence, Now: opts.Now, Logger: opts.Logger}),
	})
	a.sendWorker = !opts.DisableOutbox
	a.Connectors = connectors.NewService(connectors.ServiceDeps{
		Store: st, Access: az, Bus: bus, Box: box, Kinds: registry, Queue: a.Platform, History: a.History, Runner: a.ConnectorManager, Now: opts.Now,
	})
	a.Live = live.New(live.Deps{
		Bus: bus, Access: az, Authz: authz, Rooms: a.Rooms, Intelligences: a.Intelligences, Orgs: a.Orgs, Store: st, PublicURL: cfg.PublicURL, Logger: opts.Logger, Now: opts.Now,
		Sessions: usersSvc, SessionCheckInterval: opts.LiveSessionCheck,
	})
	a.Devices = devices.New(devices.Deps{Store: st, Users: usersSvc, Box: box, Audit: auditLog, Now: opts.Now})
	pushDelivery := webpush.NewDeliverer(webpush.DelivererDeps{
		Store: st, Sender: webpush.NewClient(vapid, cfg.PublicURL.String()), Now: opts.Now, Logger: opts.Logger,
	})
	a.Push = webpush.NewNotifier(webpush.NotifierDeps{
		Store: st, Bus: bus, Delivery: pushDelivery, PublicURL: cfg.PublicURL, Logger: opts.Logger,
		QueueSize: opts.PushQueueSize,
	})
	a.Alerts = webpush.NewAlerter(webpush.AlertDeps{
		Store: st, Bus: bus, Delivery: pushDelivery, PublicURL: cfg.PublicURL, Logger: opts.Logger, Now: opts.Now,
	})
	a.PushService = webpush.NewService(webpush.ServiceDeps{
		Store: st, VAPID: vapid, Queue: a.Push, Now: opts.Now,
	})
	a.pushWorker = !opts.DisablePush && vapid != nil
	a.transcriptHold = opts.TranscriptHold
	a.now = opts.Now
	if a.now == nil {
		a.now = time.Now
	}
	if cfg.TranscribeURL != "" {
		a.transcriber = transcribe.New(transcribe.Deps{
			Store: st, Blobs: blobs, Bus: bus, URL: cfg.TranscribeURL, Model: cfg.TranscribeModel, APIKey: cfg.TranscribeAPIKey,
			Logger: opts.Logger, Now: opts.Now, Wait: opts.TranscribeWait,
		})
	}
	a.handler = api.New(api.Deps{
		Config:        cfg,
		Users:         usersSvc,
		Rooms:         a.Rooms,
		Agents:        a.Agents,
		Orgs:          a.Orgs,
		Intelligences: a.Intelligences,
		Conversations: a.Conversations,
		Schedules:     a.Schedules,
		Connectors:    a.Connectors,
		Identities:    a.Identities,
		Devices:       a.Devices,
		Hooks:         a.ConnectorManager,
		Crashes:       a.ConnectorManager,
		FileLinks:     fileLinks,
		OutFileLinks:  a.OutFileLinks,
		Blobs:         blobs,
		Uploads:       uploadSvc,
		Audit:         auditLog,
		Settings:      settingsSvc,
		Platform:      a.Platform,
		Sends:         a.Sends,
		Live:          a.Live,
		AgentWS:       a.Gateway,
		Secrets:       a.Gateway,
		Trust:         trust,
		Push:          a.PushService,
		WebUI:         webui.Handler(cfg.PublicURL),
		Logger:        opts.Logger,
		Ready:         a.ready.Load,
		Version:       version,
	})
	return a, nil
}

// Handler returns the HTTP handler serving the API, health checks and (later) the web app.
func (a *App) Handler() http.Handler { return a.handler }

// SetupToken returns the one-time setup token; it is only useful while NeedsSetup is true.
func (a *App) SetupToken() string { return a.Users.SetupToken() }

// Start applies migrations, starts the background workers and marks the app ready
// (/readyz turns 200).
func (a *App) Start(ctx context.Context) error {
	if err := a.Store.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if a.VAPID != nil && a.VAPID.New {
		var dropped int64
		err := a.Store.WithTx(ctx, func(q *db.Queries) error {
			var err error
			dropped, err = q.DeleteAllPushSubscriptions(ctx)
			return err
		})
		if err != nil {
			return fmt.Errorf("reset push subscriptions: %w", err)
		}
		if dropped > 0 {
			a.Logger.Warn("webpush: a new VAPID key dropped the stored push subscriptions", "rows", dropped)
		}
	}
	if a.sendWorker {
		// Before the server takes requests: a send a request starts must not look interrupted.
		if err := a.Sends.Recover(ctx); err != nil {
			return fmt.Errorf("recover platform sends: %w", err)
		}
	}
	if a.transcriber == nil {
		// Without a service nothing finishes the rows left pending by a run that had one (TR-06).
		var n int64
		if err := a.Store.WithTx(ctx, func(q *db.Queries) error {
			at := a.now().UnixMilli()
			roomRows, err := q.FailPendingTranscriptions(ctx, at)
			if err != nil {
				return err
			}
			itemRows, err := q.FailPendingPlatformTranscriptions(ctx, at)
			n = roomRows + itemRows
			return err
		}); err != nil {
			return fmt.Errorf("settle pending transcriptions: %w", err)
		}
		if n > 0 {
			a.Logger.Warn("transcribe: no service is configured; pending transcriptions failed", "rows", n)
		}
	}
	// Before the server takes chunks: a temporary file no upload owns is left from a crash (LF-06). A
	// failure only leaves files behind until the next start, and never stops the server.
	if n, err := a.Uploads.RemoveOrphans(ctx); err != nil {
		a.Logger.Warn("uploads: could not remove the temporary files no upload owns", "err", err)
	} else if n > 0 {
		a.Logger.Info("uploads: removed temporary files no upload owns", "files", n)
	}
	bg, stop := context.WithCancel(context.WithoutCancel(ctx))
	a.stop = stop
	dispatcher := delivery.NewAgentDispatcher(delivery.DispatcherOptions{
		Store: a.Store, Bus: a.Bus, Agents: a.Gateway, Load: a.Gateway.Message, Trust: a.trust, Logger: a.Logger,
		TranscriptHold: a.transcriptHold,
	})
	a.background(bg, "agent-dispatcher", dispatcher.Run)
	if a.transcriber != nil {
		a.background(bg, "transcribe", a.transcriber.Run)
	}
	if a.pushWorker {
		a.background(bg, "webpush", a.Push.Run)
		// Seed before the connections start below: a connection already stored in error must not
		// alert for the outage it was already in (ALERT-10).
		a.Alerts.Seed(bg)
		a.background(bg, "webpush-alerts", a.Alerts.Run)
	}
	if a.sendWorker {
		a.background(bg, "platform-sends", a.Sends.Run)
	}
	a.ConnectorManager.Start(bg)
	a.background(bg, "platform-purge", func(ctx context.Context) error {
		return a.Platform.Run(ctx, platform.PurgeInterval, a.Rooms.ReleaseBlobs, a.Logger)
	})
	a.background(bg, "chat-history-purge", func(ctx context.Context) error {
		return a.History.Run(ctx, platform.PurgeInterval, a.Logger)
	})
	a.background(bg, "delivery-notices", a.Receipts.Run)
	a.background(bg, "schedules", a.Schedules.Run)
	a.background(bg, "uploads", func(ctx context.Context) error {
		return a.Uploads.Run(ctx, uploads.SweepInterval, a.Logger)
	})
	a.background(bg, "retention", func(ctx context.Context) error {
		return a.Rooms.RunRetention(ctx, rooms.RetentionInterval, a.Logger,
			rooms.RetentionTask{Name: "revoked_tokens", Run: a.Users.PurgeRevokedTokens},
			rooms.RetentionTask{Name: "platform_sends", Run: a.Sends.Purge},
			rooms.RetentionTask{Name: "org_invitations", Run: a.Orgs.PurgeExpiredInvitations},
			rooms.RetentionTask{Name: "schedule_runs", Run: a.Schedules.Purge})
	})
	a.ready.Store(true)
	return nil
}

// background runs fn until the app shuts down.
func (a *App) background(ctx context.Context, name string, fn func(context.Context) error) {
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		if err := fn(ctx); err != nil && ctx.Err() == nil {
			a.Logger.Error("background worker stopped", "worker", name, "err", err)
		}
	}()
}

// Shutdown marks the app not ready, stops the background workers and releases its resources.
func (a *App) Shutdown(_ context.Context) error {
	a.ready.Store(false)
	if a.stop != nil {
		a.stop()
	}
	// Close cancels the bus subscription also when Run never started (DisablePush); Run then
	// stops with the canceled context above and bg.Wait below waits for it.
	if a.Push != nil {
		a.Push.Close()
	}
	if a.Alerts != nil {
		a.Alerts.Close()
	}
	a.ConnectorManager.Close()
	a.Gateway.Close()
	a.Live.Close()
	a.bg.Wait()
	return a.Store.Close()
}

// managerNotifier writes the schedules' manager notices (HB-09) for the AI, in its DM with the manager, opening
// the DM when there is none.
type managerNotifier struct {
	store         *store.Store
	conversations *conversations.Service
}

func (n managerNotifier) NotifyManager(ctx context.Context, agentID, managerIID, text string, quickReplies []string) (string, error) {
	a, err := n.store.R().GetAgent(ctx, agentID)
	if err != nil {
		return "", err
	}
	p := authn.Principal{Kind: authn.KindAgent, UserID: a.OwnerID, AgentID: agentID}
	// Written by the server for the AI (kind system): the AI cannot edit or delete it, so it cannot hide from its
	// manager a routine it set (HB-09).
	m, err := n.conversations.SendDM(ctx, p, managerIID, rooms.PostInput{Text: text, QuickReplies: quickReplies, Kind: dto.MessageKindSystem})
	if err != nil {
		return "", err
	}
	return m.ID, nil
}
