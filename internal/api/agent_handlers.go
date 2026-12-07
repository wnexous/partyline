package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wnexous/partyline/internal/access"
	"github.com/wnexous/partyline/internal/agents"
	"github.com/wnexous/partyline/internal/api/convert"
	"github.com/wnexous/partyline/internal/api/dto"
	"github.com/wnexous/partyline/internal/api/httpx"
	"github.com/wnexous/partyline/internal/authn"
	"github.com/wnexous/partyline/internal/connectors"
	"github.com/wnexous/partyline/internal/delivery"
	"github.com/wnexous/partyline/internal/platform"
	"github.com/wnexous/partyline/internal/rooms"
	"github.com/wnexous/partyline/internal/store/db"
	"github.com/wnexous/partyline/internal/validation"
)

// Agent history page sizes (TOOL-05).
const (
	agentHistoryDefault = 20
	agentHistoryMax     = 100
)

var (
	errAgentRateLimited = httpx.NewError(http.StatusTooManyRequests, dto.ErrorCodeRateLimited, "rate limited: at most 30 messages per minute")
	errAmbiguousRoom    = httpx.NewError(http.StatusConflict, dto.ErrorCodeConflict, "ambiguous room name")
	errMessageNotFound  = httpx.NewError(http.StatusNotFound, dto.ErrorCodeNotFound, "message not found")
	errReactNotChat     = httpx.NewError(http.StatusUnprocessableEntity, dto.ErrorCodeInvalid, "can only react to chat messages")
	// A message that arrived on one of the AI's connections is no message of a room (CID-22): it cannot be
	// quoted in one, and the answer says how to answer it.
	errUnsupportedQuote = httpx.NewError(http.StatusUnprocessableEntity, dto.ErrorCodeUnsupported,
		"a message from a connection cannot be quoted in a room; answer it with reply, or with send_message or send_file naming the connection and the chat")
)

// errNotMember answers a room reference the agent is not a member of (TOOL-04).
func errNotMember(room string) error {
	return httpx.NewError(http.StatusForbidden, dto.ErrorCodeForbidden, "not a member of room "+room)
}

// agentAPIRoutes are the endpoints of the Claude Code channel; agent tokens only (TOK-03).
func (s *server) agentAPIRoutes(mux *http.ServeMux) {
	s.handle(mux, "GET /api/v1/agent/rooms", s.agentOnly(s.agentRooms))
	s.handle(mux, "GET /api/v1/agent/rooms/{room}/info", s.agentOnly(s.agentRoomInfo))
	s.handle(mux, "GET /api/v1/agent/rooms/{room}/messages", s.agentOnly(s.agentHistory))
	s.handle(mux, "GET /api/v1/agent/rooms/{room}/unread", s.agentOnly(s.agentUnread))
	s.handle(mux, "PUT /api/v1/agent/rooms/{room}/notifications", s.agentOnly(s.agentSetNotifications))
	s.handle(mux, "POST /api/v1/agent/rooms/{room}/messages", s.agentOnly(s.agentPost))
	s.handle(mux, "POST /api/v1/agent/messages/{id}/reply", s.agentOnly(s.agentReply))
	s.handle(mux, "PATCH /api/v1/agent/messages/{id}", s.agentOnly(s.agentEdit))
	s.handle(mux, "DELETE /api/v1/agent/messages/{id}", s.agentOnly(s.agentDelete))
	s.handle(mux, "POST /api/v1/agent/connections/{id}/chats/{chat}/messages", s.agentOnly(s.agentConnectionSend))
	s.handle(mux, "GET /api/v1/agent/connections/{id}/chats/{chat}/history", s.agentOnly(s.chatHistory))
	s.handle(mux, "POST /api/v1/agent/connections/{id}/chats/{chat}/history/fetch", s.agentOnly(s.fetchChatHistory))
	s.handle(mux, "POST /api/v1/agent/messages/{id}/react", s.agentOnly(s.agentReact))
	s.handle(mux, "POST /api/v1/agent/messages/read", s.agentOnly(s.agentMarkRead))
	s.handle(mux, "POST /api/v1/agent/connections/{id}/presence", s.agentOnly(s.agentSetPresence))
	s.handle(mux, "GET /api/v1/agent/attachments/{id}", s.agentOnly(s.agentAttachment))
	s.handle(mux, "POST /api/v1/agent/register", s.agentRegister)
	s.handle(mux, "GET /api/v1/agent/pending", agentPendingGone)
	s.handle(mux, "DELETE /api/v1/agent/token", s.revokeOwnAgentToken)
	s.handle(mux, "GET /api/v1/agent/agents", s.ownerAgents)
	s.handle(mux, "GET /api/v1/agent/session", s.agentSession)
	s.handle(mux, "GET /api/v1/agent/whoami", s.agentWhoAmI)
	s.handle(mux, "GET /api/v1/agent/orgs", s.agentOrgs)
}

// agentToken returns the principal of a request made with an agent token; no registered agent
// is needed.
func agentToken(r *http.Request) (authn.Principal, error) {
	p, ok := authn.PrincipalFrom(r.Context())
	if !ok {
		return authn.Principal{}, errNotLoggedIn
	}
	if p.Kind != authn.KindAgent {
		return authn.Principal{}, agents.ErrAgentTokenRequired
	}
	return p, nil
}

// agentSession reports whether the machine and folder named in the headers have an AI, whether
// it is online, its app, when its principal session connected and every live session it holds, and
// changes nothing (SES-01, SESS-19). When the headers also name an organization, a
// position or a parent (--org, --position, --parent), it answers with the refusal the session itself
// would get for them - 403, 409 or 422, in the same words - so that the launcher can tell the person
// before it starts the harness (ORG-05); that check changes nothing either.
func (s *server) agentSession(w http.ResponseWriter, r *http.Request) error {
	p, err := agentToken(r)
	if err != nil {
		return err
	}
	id, err := agents.FolderIDFromHeader(r.Header)
	if err != nil {
		return err
	}
	a, found, err := s.Agents.LookupFolder(r.Context(), p.UserID, id)
	if err != nil {
		return err
	}
	if err := s.Agents.CheckStart(r.Context(), p.UserID, id); err != nil {
		return err
	}
	out := dto.SessionState{}
	if found {
		ref := dto.IntelligenceRef{ID: a.ID, Kind: dto.IntelligenceKindAI, Role: dto.IntelligenceRoleAI}
		rows, err := s.Intelligences.Rows(r.Context(), []string{a.ID})
		if err != nil {
			return err
		}
		if row, ok := rows[a.ID]; ok {
			ref = convert.IntelligenceRef(row, dto.IntelligenceRoleAI, "")
		}
		out = dto.SessionState{Exists: true, Intelligence: &ref, App: a.Harness, Sessions: []dto.SessionInfo{}}
		for _, live := range s.Agents.Sessions(a.ID) {
			out.Sessions = append(out.Sessions, dto.SessionInfo{Label: live.Label, Harness: live.Harness, ConnectedAt: live.Since.UTC(), CanBePrincipal: live.CanBePrincipal, Outdated: live.Outdated})
		}
		// Online is true while any session is live; ConnectedAt is the principal's start when it is live, else
		// the earliest live session's (SESS-19).
		var earliest time.Time
		for i, live := range s.Agents.Sessions(a.ID) {
			if i == 0 || live.Since.Before(earliest) {
				earliest = live.Since
			}
		}
		if len(out.Sessions) > 0 {
			since := earliest.UTC()
			if live, ok := s.Agents.Live(a.ID); ok {
				since = live.Since.UTC()
			}
			out.Online, out.ConnectedAt = true, &since
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// agentWhoAmI returns the intelligence of the token's owner, for `partyline login`, and their default
// organization. It needs no folder and no registered AI.
func (s *server) agentWhoAmI(w http.ResponseWriter, r *http.Request) error {
	p, err := agentToken(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	st, inOrg, err := s.Orgs.Authz().DefaultStandingOf(ctx, p.UserID)
	if err != nil {
		return err
	}
	rows, err := s.Intelligences.Rows(ctx, []string{p.UserID})
	if err != nil {
		return err
	}
	out := dto.AgentWhoAmI{
		IntelligenceRef: dto.IntelligenceRef{ID: p.UserID, Kind: dto.IntelligenceKindHuman, Role: dto.IntelligenceRoleUser},
	}
	if row, ok := rows[p.UserID]; ok {
		out.IntelligenceRef = convert.IntelligenceRef(row, dto.IntelligenceRoleUser, "")
	}
	if inOrg {
		out.Organization = &dto.ContactOrg{ID: st.Org.ID, Name: st.Org.Name, Slug: st.Org.Slug}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// agentOrgs lists the organizations the token's user belongs to, for `partyline orgs` and the line `partyline
// login` prints (ORG-04): the user's permission in each and the one a new AI of theirs joins when --org is not
// given. It is the user's own view, whatever AI the request acts as, and it needs no folder and no AI. It reads
// the memberships when asked, so a change shows on the next request.
func (s *server) agentOrgs(w http.ResponseWriter, r *http.Request) error {
	p, err := agentToken(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	mine, err := s.Orgs.ListMine(ctx, p.UserID)
	if err != nil {
		return err
	}
	home, hasHome, err := s.Orgs.Authz().DefaultStandingOf(ctx, p.UserID)
	if err != nil {
		return err
	}
	out := dto.List[dto.AgentOrg]{Items: make([]dto.AgentOrg, 0, len(mine))}
	for _, m := range mine {
		out.Items = append(out.Items, dto.AgentOrg{
			ID: m.ID, Name: m.Name, Slug: m.Slug, Permission: string(m.Permission),
			Default: hasHome && home.Org.ID == m.ID,
		})
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// agentOf finds the AI a request acts as: the one of the machine and folder named in the
// headers, created on first sight (AID-04). A request that names no folder, or one the server
// cannot use, is refused (AID-05).
func (s *server) agentOf(r *http.Request, p authn.Principal) (db.Agent, error) {
	id, err := agents.FolderIDFromHeader(r.Header)
	if err != nil {
		return db.Agent{}, err
	}
	a, err := s.Agents.ResolveFolder(r.Context(), p.UserID, id, false)
	if err != nil {
		return db.Agent{}, err
	}
	s.Agents.TouchSeen(r.Context(), a.ID) // a call without a socket is the AI's only sign of life (SESS-50)
	return a, nil
}

// ownerAgents lists the agents the token's owner owns, like GET /agents, for
// `partyline agents` (CLI-02). Agent tokens only; no AI is needed.
func (s *server) ownerAgents(w http.ResponseWriter, r *http.Request) error {
	p, ok := authn.PrincipalFrom(r.Context())
	if !ok {
		return errNotLoggedIn
	}
	if p.Kind != authn.KindAgent {
		return agents.ErrAgentTokenRequired
	}
	list, err := s.Agents.ListVisible(r.Context(), authn.Principal{Kind: authn.KindUser, UserID: p.UserID})
	if err != nil {
		return err
	}
	out := dto.List[dto.Agent]{Items: []dto.Agent{}}
	for _, a := range list {
		if a.OwnerID == p.UserID {
			out.Items = append(out.Items, s.agentWithSessions(a))
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// revokeOwnAgentToken revokes the agent token the request is made with, so `partyline setup
// --uninstall` can cut the machine off without a browser (ONB-09). It needs no registered
// agent. Agent tokens only: user tokens are revoked from the web app.
func (s *server) revokeOwnAgentToken(w http.ResponseWriter, r *http.Request) error {
	p, ok := authn.PrincipalFrom(r.Context())
	if !ok {
		return errNotLoggedIn
	}
	if p.Kind != authn.KindAgent || p.TokenID == "" {
		return agents.ErrAgentTokenRequired
	}
	if err := s.Users.RevokeToken(r.Context(), p.UserID, p.TokenID); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// errPendingRemoved answers the pull route Partyline dropped with AD-035.
var errPendingRemoved = httpx.NewError(http.StatusGone, dto.ErrorCodeGone,
	"GET /agent/pending was removed in v0.12.1 (AD-035): messages are pushed to the agent WebSocket; update partyline")

// agentPendingGone is the tombstone of GET /agent/pending, which no supported harness calls since AD-035.
// An old client still gets its 410 after the agent-token check, and a session of a removed harness keeps
// its own 410 harness_removed (FolderIDFromHeader). It resolves no AI, creates none, writes nothing and
// stamps no sign of life: a call to a removed route is no use of the AI.
func agentPendingGone(_ http.ResponseWriter, r *http.Request) error {
	p, ok := authn.PrincipalFrom(r.Context())
	if !ok {
		return errNotLoggedIn
	}
	if p.Kind != authn.KindAgent {
		return agents.ErrAgentTokenRequired
	}
	if _, err := agents.FolderIDFromHeader(r.Header); err != nil {
		return err
	}
	return errPendingRemoved
}

// agentAttachment serves a file the AI may read: an attachment of a room it can view, else a file
// of a platform message it holds, acknowledged or not (CID-09). Any other id is a 404, so a caller
// learns nothing about files it cannot read.
func (s *server) agentAttachment(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	id := r.PathValue("id")
	a, err := s.Rooms.Attachment(r.Context(), p, id)
	if err == nil {
		return s.serveAttachment(w, r, a)
	}
	if !errors.Is(err, access.ErrNotFound) || s.Platform == nil {
		return err
	}
	f, perr := s.Platform.Attachment(r.Context(), p.AgentID, id)
	switch {
	case errors.Is(perr, platform.ErrNotFound):
		return err
	case perr != nil:
		return perr
	}
	return s.serveBlob(w, r, f.SHA256, f.Name, f.Mime)
}

// agentRegister resolves the AI of the machine and folder named in the headers, as the
// WebSocket does, without opening one: the AI stays offline. A session that names no folder is
// refused (AID-05). Agent tokens only.
func (s *server) agentRegister(w http.ResponseWriter, r *http.Request) error {
	p, err := agentToken(r)
	if err != nil {
		return err
	}
	id, err := agents.FolderIDFromHeader(r.Header)
	if err != nil {
		return err
	}
	row, err := s.Agents.RegisterFolder(r.Context(), p.UserID, id)
	if err != nil {
		return err
	}
	s.Agents.TouchSeen(r.Context(), row.Agent.ID)
	httpx.WriteJSON(w, http.StatusOK, dto.AgentInfo{
		ID: row.Agent.ID, Name: row.Handle, DisplayName: row.ProfileName, Owner: row.OwnerUsername,
	})
	return nil
}

// agentOnly requires an agent token and resolves the AI from the token's owner and the machine
// and folder named in the headers (agentOf), never from client-supplied ids.
func (s *server) agentOnly(h principalFunc) apiFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		p, ok := authn.PrincipalFrom(r.Context())
		if !ok {
			return errNotLoggedIn
		}
		if p.Kind != authn.KindAgent {
			return agents.ErrAgentTokenRequired
		}
		a, err := s.agentOf(r, p)
		if err != nil {
			return err
		}
		p.AgentID = a.ID
		return h(w, r.WithContext(authn.WithPrincipal(r.Context(), p)), p)
	}
}

// callingSession resolves the session an agent API request acts as (SN-01, SN-05): the live id and the
// folder headers give its label, and the harness session id its key, which outlives the label. A
// malformed harness session header is refused as on connect, so a typo never reads another session's
// state.
func (s *server) callingSession(r *http.Request, p authn.Principal) (agents.CallingSession, error) {
	harness, err := agents.HarnessSessionFromHeader(r.Header)
	if err != nil {
		return agents.CallingSession{}, err
	}
	folder, err := url.PathUnescape(r.Header.Get(dto.HeaderFolder))
	if err != nil {
		folder = "" // an unusable folder header names no worktree, as for a post (SESS-29)
	}
	return s.Agents.CallingSessionOf(r.Context(), p.AgentID, r.Header.Get(dto.HeaderLive), folder, harness)
}

// agentUnread returns the messages of the room the calling session had not read yet, oldest first and at
// most agents.UnreadLimit of them, and marks them read (SN-05). The filters are the ones of the pushed
// catch-up (SN-03, SN-03a): the session's own messages are not part of it (SN-06), nothing from before the
// AI's membership (ROOM-01), no agent message written while the loop guard paused the room (DLV-08), no
// message it acknowledged, and in trusted mode no untrusted message. The frames carry the trust of their
// author for the AI and never the context flag: they are what the session reads, not the catch-up of a
// pushed message.
func (s *server) agentUnread(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	room, err := s.resolveRoom(r.Context(), p, r.PathValue("room"))
	if err != nil {
		return err
	}
	cs, err := s.callingSession(r, p)
	if err != nil {
		return err
	}
	views, skipped, err := s.Agents.ReadSessionUnread(r.Context(), p.AgentID, room.ID, cs, agents.UnreadLimit)
	if err != nil {
		return err
	}
	trustedOnly, err := s.Agents.TrustedOnly(r.Context(), p.AgentID, room.ID)
	if err != nil {
		return err
	}
	list, err := s.Rooms.Details(r.Context(), views)
	if err != nil {
		return err
	}
	out := dto.AgentUnread{Room: delivery.RoomRef(room.ID, room.Name, room.Kind), Messages: make([]dto.AgentMessage, 0, len(list)), Skipped: skipped}
	trust := s.Trust.Open()
	for _, m := range list {
		// A message the AI wrote itself is trusted for its own sessions, as the live push says (SESS-37).
		trusted := true
		if dto.AuthorKind(m.AuthorKind) != dto.AuthorKindAgent || m.AuthorID != p.AgentID {
			if trusted, err = trust.Trusts(r.Context(), delivery.AuthorOf(m.MessageView), p.AgentID); err != nil {
				return err
			}
		}
		if trustedOnly && !trusted {
			continue // SN-03, SR2-07: in trusted mode an untrusted message is no context either
		}
		out.Messages = append(out.Messages, agentMessage(room, m, trusted))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// agentSetNotifications sets the notification setting of the calling session in one room (SN-02).
func (s *server) agentSetNotifications(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	var req dto.NotifyRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if !agents.ValidNotify(req.Notify) {
		return httpx.Invalid(map[string]string{"notify": "must be on or mentions"})
	}
	room, err := s.resolveRoom(r.Context(), p, r.PathValue("room"))
	if err != nil {
		return err
	}
	cs, err := s.callingSession(r, p)
	if err != nil {
		return err
	}
	if err := s.Agents.SetSessionNotify(r.Context(), p.AgentID, cs.Key, room.ID, cs.IsPrincipal, req.Notify); err != nil {
		return err
	}
	notification, _, err := s.Agents.SessionNotification(r.Context(), p.AgentID, room.ID, cs)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, roomNotification(notification))
	return nil
}

// roomNotification renders one session's notification state of a room for the API.
func roomNotification(n agents.SessionRoomNotification) dto.RoomNotification {
	return dto.RoomNotification{RoomID: n.RoomID, Name: n.Name, Kind: n.Kind, Notify: n.Notify, Unread: n.Unread}
}

// agentRooms lists the agent's rooms with their members (TOOL-09), and for the calling session its unread
// count and notification setting in each (SN-05).
func (s *server) agentRooms(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	states, err := s.Agents.SessionRooms(r.Context(), p.AgentID)
	if err != nil {
		return err
	}
	cs, err := s.callingSession(r, p)
	if err != nil {
		return err
	}
	notifications, err := s.Agents.SessionNotifications(r.Context(), p.AgentID, cs)
	if err != nil {
		return err
	}
	byRoom := make(map[string]agents.SessionRoomNotification, len(notifications))
	for _, n := range notifications {
		byRoom[n.RoomID] = n
	}
	out := dto.List[dto.AgentRoom]{Items: make([]dto.AgentRoom, 0, len(states))}
	for _, st := range states {
		room, err := s.Rooms.Get(r.Context(), p, st.ID)
		if err != nil {
			return err
		}
		members, err := s.Rooms.Members(r.Context(), p, st.ID)
		if err != nil {
			return err
		}
		n := byRoom[st.ID]
		ar := dto.AgentRoom{
			ID: room.ID, Kind: dto.ConversationKind(room.Kind), Name: st.Name, Description: room.Description,
			Owner: groupOwner(room), Members: make([]dto.RoomMember, len(members)), Unread: n.Unread, Notify: n.Notify,
		}
		for _, part := range room.Participants {
			if part.ID != p.AgentID { // a DM, seen from the AI: the other participant
				with := convert.IntelligenceRef(part.Intelligence, dto.IntelligenceRole(part.Role), part.Platform)
				ar.With = &with
			}
		}
		for i, m := range members {
			ar.Members[i] = s.toMember(r.Context(), m)
		}
		out.Items = append(out.Items, ar)
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// groupOwner is the person who holds a group, whom the members list leaves out: the owner reads and
// writes the room through its ownership, not through a member row (TOOL-10). A DM has none, since
// its two participants are the conversation, and so has an owner without a profile.
func groupOwner(room rooms.Room) *dto.IntelligenceRef {
	if room.Kind != string(dto.ConversationKindGroup) || room.OwnerIntelligence.ID == "" {
		return nil
	}
	ref := convert.IntelligenceRef(room.OwnerIntelligence, dto.IntelligenceRoleUser, "")
	return &ref
}

// agentRoomInfo returns the room's name, instructions, members and the agent's own
// membership with its settings (INS-02).
func (s *server) agentRoomInfo(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	st, err := s.resolveRoom(r.Context(), p, r.PathValue("room"))
	if err != nil {
		return err
	}
	room, err := s.Rooms.Get(r.Context(), p, st.ID)
	if err != nil {
		return err
	}
	members, err := s.Rooms.Members(r.Context(), p, st.ID)
	if err != nil {
		return err
	}
	// INS-04, INS-06, SR2-07: the instructions, and the name and description, are trusted only when
	// the identity that last wrote them instructs the calling agent (its host or an instructor).
	trust := s.Trust.Open()
	instructionsTrusted, err := trust.Trusts(r.Context(), room.InstructionsBy, p.AgentID)
	if err != nil {
		return err
	}
	textTrusted, err := trust.Trusts(r.Context(), room.UpdatedBy, p.AgentID)
	if err != nil {
		return err
	}
	out := dto.RoomInfo{
		Room: delivery.RoomRef(st.ID, st.Name, st.Kind), Instructions: room.Instructions,
		InstructionsBy:      room.InstructionsByName,
		InstructionsTrusted: room.Instructions != "" && instructionsTrusted,
		RoomTextTrusted:     textTrusted,
		Owner:               groupOwner(room),
		Members:             make([]dto.RoomMember, len(members)),
	}
	cs, err := s.callingSession(r, p)
	if err != nil {
		return err
	}
	notification, _, err := s.Agents.SessionNotification(r.Context(), p.AgentID, st.ID, cs)
	if err != nil {
		return err
	}
	out.Unread, out.Notify = notification.Unread, notification.Notify
	for i, m := range members {
		out.Members[i] = s.toMember(r.Context(), m)
		if out.Members[i].Kind == dto.MemberKindAgent && m.MemberID == p.AgentID {
			out.Me = out.Members[i]
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// resolveRoom finds the agent's room by id, by "@handle" of the other participant of one of its
// DMs, else by name (case-insensitive) among its groups. A DM is never found by a name, its
// title being the other
// participant's display name, which is not unique (DM-03). Unknown rooms and rooms without the
// agent are 403 "not a member of room <room>" (TOOL-04); a name shared by several of its groups
// is 409.
func (s *server) resolveRoom(ctx context.Context, p authn.Principal, ref string) (agents.RoomState, error) {
	states, err := s.Agents.SessionRooms(ctx, p.AgentID)
	if err != nil {
		return agents.RoomState{}, err
	}
	handle, isHandle := strings.CutPrefix(ref, "@")
	var byName []agents.RoomState
	for _, st := range states {
		isDM := st.Kind == string(dto.ConversationKindDM)
		if st.ID == ref {
			return st, nil
		}
		if isDM {
			if isHandle && handle != "" && strings.EqualFold(st.WithHandle, handle) {
				return st, nil
			}
			continue
		}
		if strings.EqualFold(st.Name, ref) || agents.Slug(st.Name) == ref {
			byName = append(byName, st)
		}
	}
	switch len(byName) {
	case 1:
		return byName[0], nil
	case 0:
		return agents.RoomState{}, errNotMember(ref)
	default:
		return agents.RoomState{}, errAmbiguousRoom
	}
}

// agentHistory returns up to 100 messages (default 20), newest first, before an optional
// message id, each with the trusted flag for this agent (TOOL-05).
func (s *server) agentHistory(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	room, err := s.resolveRoom(r.Context(), p, r.PathValue("room"))
	if err != nil {
		return err
	}
	pg, err := httpx.ParsePage(r, agentHistoryDefault, agentHistoryMax)
	if err != nil {
		return err
	}
	page := rooms.Page{Limit: pg.Limit}
	if pg.Before != "" {
		ref, err := s.Rooms.MessageRef(r.Context(), pg.Before)
		if err != nil || ref.RoomID != room.ID {
			return httpx.Invalid(map[string]string{"before": "must be a message of the room"})
		}
		page.BeforeSeq = ref.Seq
	}
	list, more, err := s.Rooms.Messages(r.Context(), p, room.ID, page)
	if err != nil {
		return err
	}
	out := dto.Page[dto.AgentMessage]{Items: make([]dto.AgentMessage, len(list)), HasMore: more}
	trust := s.Trust.Open() // one for the page: the AI's links are read once (SR2-07)
	for i, m := range list {
		trusted, err := trust.Trusts(r.Context(), delivery.AuthorOf(m.MessageView), p.AgentID)
		if err != nil {
			return err
		}
		out.Items[i] = agentMessage(room, m, trusted)
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func agentMessage(room agents.RoomState, m rooms.Message, trusted bool) dto.AgentMessage {
	return dto.AgentMessage{
		Room:    delivery.RoomRef(room.ID, room.Name, room.Kind),
		Trusted: trusted,
		Message: convert.Message(m),
	}
}

// agentPost posts JSON or multipart as the agent (TOOL-03, TOOL-07), 30 per minute (TOOL-08).
func (s *server) agentPost(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	room, err := s.resolveRoom(r.Context(), p, r.PathValue("room"))
	if err != nil {
		return err
	}
	if !s.Agents.AllowPost(p.AgentID) {
		return errAgentRateLimited
	}
	return s.postTo(w, r, p, room.ID)
}

// agentTarget loads a message of one of the agent's rooms; 404 "message not found" for
// unknown messages and messages of other rooms.
func (s *server) agentTarget(ctx context.Context, p authn.Principal, id string) (rooms.Message, error) {
	ref, err := s.Rooms.MessageRef(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return rooms.Message{}, errMessageNotFound
	}
	if err != nil {
		return rooms.Message{}, err
	}
	orig, err := s.Rooms.GetMessage(ctx, p, ref.RoomID, id)
	if err != nil {
		return rooms.Message{}, errMessageNotFound // the agent is not in the message's room
	}
	return orig, nil
}

// agentEdit replaces the text of a message the AI wrote in one of its rooms (EDT-08). A message that is no message
// of one of its rooms is unknown (404); one it did not write is 403. It uses one of the AI's 30 posts a minute
// (TOOL-08).
func (s *server) agentEdit(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	var req dto.EditMessageRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	orig, err := s.agentTarget(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	if !s.Agents.AllowPost(p.AgentID) {
		return errAgentRateLimited
	}
	m, err := s.Rooms.EditMessage(r.Context(), p, orig.RoomID, orig.ID, req.Text)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, convert.Message(m))
	return nil
}

// agentDelete deletes a message the AI wrote in one of its rooms and answers with the placeholder (DLT-08). An AI
// never manages a group, so it deletes its own messages only. It uses one of the AI's 30 posts a minute.
func (s *server) agentDelete(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	orig, err := s.agentTarget(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	if !s.Agents.AllowPost(p.AgentID) {
		return errAgentRateLimited
	}
	m, err := s.Rooms.DeleteMessage(r.Context(), p, orig.RoomID, orig.ID)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, convert.Message(m))
	return nil
}

// agentReply answers a message in its room with reply_to set; a reply to a chat message
// goes to that chat only (TOOL-02). A message that is no message of one of its rooms may be one
// that arrived on a connection the AI operates: the answer then goes to that message's chat through
// the connection (CID-15).
func (s *server) agentReply(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	var req dto.ReplyRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	id := r.PathValue("id")
	orig, err := s.agentTarget(r.Context(), p, id)
	if errors.Is(err, errMessageNotFound) {
		return s.replyOnConnection(w, r, p, id, req)
	}
	if err != nil {
		return err
	}
	if !s.Agents.AllowPost(p.AgentID) {
		return errAgentRateLimited
	}
	m, err := s.Rooms.Post(r.Context(), p, orig.RoomID, rooms.PostInput{Text: req.Text, ReplyTo: orig.ID, SessionLabel: s.sessionLabel(r, p)})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, agentPosted(m))
	return nil
}

// replyOnConnection answers a message of the AI's platform queue, acknowledged or not until its
// record is purged: the text goes to the message's chat through the connection, unsigned, quoting the
// message (CID-15). A message that is not in the AI's own queue, another AI's included, is unknown
// (404). The answer is 201 with the state of the send when the platform took the text, and 202 when it
// did not yet: the state is pending, carries the reason and Partyline retries (CID-18). With quote false
// the text goes to the same chat without quoting the message (CID-34). typing overrides the connection's
// typing setting (TP-01b); with read_receipts on, the message and the earlier ones of its chat are marked
// read first (TP-04b).
func (s *server) replyOnConnection(w http.ResponseWriter, r *http.Request, p authn.Principal, id string, req dto.ReplyRequest) error {
	if s.Platform == nil || s.Sends == nil {
		return errMessageNotFound
	}
	ev, err := s.Platform.Get(r.Context(), p.AgentID, id)
	if errors.Is(err, platform.ErrNotFound) {
		return errMessageNotFound
	}
	if err != nil {
		return err
	}
	in := connectors.SendInput{AgentID: p.AgentID, ConnectorID: ev.ConnectionID, ChatID: ev.ChatID, Text: req.Text, ReplyTo: ev.ExternalID, Typing: req.Typing}
	if req.Quote != nil && !*req.Quote {
		in.ReplyTo = ""
	}
	if err := s.Sends.Check(r.Context(), in); err != nil {
		return err
	}
	// TP-04b: the message answered, and the earlier ones of its chat, get their blue ticks before the
	// answer types, when the connection's read_receipts is on.
	s.Sends.MarkReadThrough(r.Context(), p.AgentID, ev.ConnectionID, ev.ChatID, ev.Seq)
	return s.sendOnConnection(w, r, p, in)
}

// sendOnConnection sends what the AI wrote through its connection and answers with the state of the send
// (CID-15, CID-16); the uploads it names are used up once the send was attempted. A request that is refused (not the operator, not a chat of the connection, unusable
// text) is refused before the AI's posting limit is looked at, so that it does not use it up and the AI
// keeps seeing why it was refused; a valid one counts like every other post (TOOL-08). A file is sent
// once: a platform that refuses it is 502 with the reason, since nothing will send it again (CID-32).
func (s *server) sendOnConnection(w http.ResponseWriter, r *http.Request, p authn.Principal, in connectors.SendInput) error {
	_, err := s.sendUpload(w, r, p, in, "")
	return err
}

// sendUpload is sendOnConnection for a send whose file is the upload uploadID (none when empty), and
// tells whether the send was attempted: then the upload is used up, whatever the platform did.
func (s *server) sendUpload(w http.ResponseWriter, r *http.Request, p authn.Principal, in connectors.SendInput, uploadID string) (bool, error) {
	if err := s.Sends.Check(r.Context(), in); err != nil {
		return false, err
	}
	if !s.Agents.AllowPost(p.AgentID) {
		return false, errAgentRateLimited
	}
	res, err := s.Sends.Send(r.Context(), in)
	if err != nil {
		return false, err
	}
	if uploadID != "" {
		// The file was sent once, or failed: either way nothing sends it again, and the upload goes
		// (CID-32). Its blob, which nothing references, goes with the blob sweep.
		if err := s.Uploads.Consume(context.WithoutCancel(r.Context()), uploadOwner(p), []string{uploadID}); err != nil {
			s.Logger.ErrorContext(r.Context(), "uploads: release the upload of a send", "err", err,
				"request_id", httpx.RequestID(r.Context()))
		}
	}
	if res.Status == dto.PlatformSendStatusFailed {
		what := "message" // only a file fails at the first attempt; say it right of anything that does
		if in.File != nil {
			what = "file"
		}
		return true, httpx.NewError(http.StatusUnprocessableEntity, dto.ErrorCodePlatformRefused, "the platform did not take the "+what+": "+res.Error)
	}
	writePlatformSend(w, res)
	return true, nil
}

// reactOnConnection reacts to a message of the AI's platform queue through its connection (CID-33). A
// request that is refused (not the operator, a platform without reactions, a message without a platform
// id, not one emoji) is refused before the AI's posting limit is looked at; a valid one counts like every
// other post (TOOL-08). A reaction is attempted once: a platform that refuses it is 502 with the reason.
func (s *server) reactOnConnection(w http.ResponseWriter, r *http.Request, p authn.Principal, ev platform.Event, emoji string) error {
	if s.Sends == nil {
		return errMessageNotFound
	}
	in := connectors.ReactInput{
		AgentID: p.AgentID, ConnectorID: ev.ConnectionID, ChatID: ev.ChatID,
		TargetID: ev.ExternalID, TargetSenderID: ev.SenderID, TargetFromSelf: ev.FromSelf, Emoji: emoji,
	}
	if err := s.Sends.CheckReaction(r.Context(), in); err != nil {
		return err
	}
	if !s.Agents.AllowPost(p.AgentID) {
		return errAgentRateLimited
	}
	res, err := s.Sends.React(r.Context(), in)
	if err != nil {
		return err
	}
	if res.Status == dto.PlatformSendStatusFailed {
		return httpx.NewError(http.StatusUnprocessableEntity, dto.ErrorCodePlatformRefused, "the platform did not take the reaction: "+res.Error)
	}
	writePlatformSend(w, res)
	return nil
}

// agentConnectionSend writes to a chat of a connection the AI operates: the connection and the chat
// are Partyline's ids, as a platform event carries them (CID-16), or the address of a chat the connection
// has not heard from (CID-31). The body is JSON with the text, or multipart with a caption and one file
// (CID-32); either may attach one finished upload session of the AI instead (upload_ids, LF-04), for a
// file larger than one request; as_document sends that file as a document, kept as it is, and is 422
// without a file (AD-01). A JSON body may ask a question: its quick replies are validated like a
// room's, and the text that goes out is the text with the options numbered after it (QR-20), because a
// chat renders no buttons. An AI that is a member of the
// connection's organization and is not its operator is refused with 403 not_operator (CID-03); an AI that
// is no member of it gets 404, as for a connection that does not exist, so the answer reveals nothing about
// it (AD-016: the AI acts as itself, not through its host). A chat of another connection is 404
// unknown_chat (CID-17).
func (s *server) agentConnectionSend(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	upload := isMultipart(r)
	var req dto.SendToChatRequest
	if !upload {
		if err := httpx.DecodeJSON(w, r, &req); err != nil {
			return err
		}
		if len(req.QuickReplies) > 0 {
			if err := rooms.ValidateQuickReplyLabels(req.QuickReplies); err != nil {
				return err
			}
		}
	}
	if s.Sends == nil {
		return access.ErrNotFound
	}
	connectionID := r.PathValue("id")
	if err := s.Connectors.Require(r.Context(), p, connectionID, dto.LevelUse); err != nil {
		return err // access.ErrNotFound: the AI is no member of its organization (or it does not exist)
	}
	in := connectors.SendInput{AgentID: p.AgentID, ConnectorID: connectionID, ChatID: r.PathValue("chat"),
		Text: rooms.NumberedOptions(req.Text, req.QuickReplies), Typing: req.Typing}
	uploadIDs, asDocument := req.UploadIDs, req.AsDocument
	if upload {
		// A caption and a file, read after the AI is known to belong to the connection's organization (CID-32).
		form, err := s.readConnectionUpload(r, connectionID)
		defer form.cleanup()
		if err != nil {
			return err
		}
		in.Text, in.File, uploadIDs, asDocument, in.Typing = form.text, form.file, form.uploadIDs, form.asDocument, form.typing
	}
	if asDocument && in.File == nil && len(uploadIDs) == 0 {
		return errDocumentNoFile
	}
	if len(uploadIDs) == 0 {
		if in.File != nil {
			in.File.AsDocument = asDocument
		}
		return s.sendOnConnection(w, r, p, in)
	}
	if in.File != nil || len(uploadIDs) > 1 {
		return errOneFile
	}
	// One send of an upload at a time, and none after one used it: a client whose answer was lost (a
	// proxy's timeout) does not send the file twice.
	key := string(uploadOwner(p).Kind) + "|" + p.AgentID + p.UserID + "|" + uploadIDs[0]
	if err := s.connectionUploads.begin(key); err != nil {
		return err
	}
	attempted := false
	defer func() { s.connectionUploads.end(key, attempted) }()
	file, err := s.uploadedFile(r.Context(), p, uploadIDs[0])
	if err != nil {
		return err
	}
	file.AsDocument = asDocument
	in.File = file
	attempted, err = s.sendUpload(w, r, p, in, uploadIDs[0])
	return err
}

// errOneFile refuses a send through a connection that carries more than one file.
var errOneFile = httpx.Invalid(map[string]string{"file": "send one file at a time"})

// errDocumentNoFile refuses as_document on a send through a connection that carries no file (AD-01).
var errDocumentNoFile = httpx.Invalid(map[string]string{"as_document": "applies to a file: send one with it, or leave as_document out"})

// uploadedFile is the file of a finished upload session of p, read from the blob store as a stream by
// the connector (LF-04).
func (s *server) uploadedFile(ctx context.Context, p authn.Principal, id string) (*connectors.SendFile, error) {
	if s.Uploads == nil {
		return nil, httpx.NewError(http.StatusBadRequest, dto.ErrorCodeInvalid, "this server takes no upload sessions")
	}
	list, err := s.Uploads.Finished(ctx, uploadOwner(p), []string{id})
	if err != nil {
		return nil, err
	}
	u := list[0]
	return &connectors.SendFile{Name: u.Name, Mime: u.Mime, Size: u.Size, Open: func() (io.ReadCloser, error) {
		return s.Blobs.Open(u.SHA256)
	}}, nil
}

// isMultipart tells whether the request is a form upload.
func isMultipart(r *http.Request) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return mt == "multipart/form-data"
}

// connectionForm is the multipart body of a send through a connection. cleanup removes the temporary
// file that holds the file part; it is safe to call whatever happened.
type connectionForm struct {
	text       string
	file       *connectors.SendFile
	uploadIDs  []string
	asDocument bool
	typing     *bool
	temp       string
}

func (f connectionForm) cleanup() {
	if f.temp != "" {
		_ = os.Remove(f.temp)
	}
}

// readConnectionUpload reads the multipart body of a send through a connection: the caption (and any
// upload_ids) in the message part (a dto.SendToChatRequest) and at most one file in a file part. The
// file is written to a temporary file on the data disk as it arrives, never held in memory, and is
// removed by cleanup once the send is over, because the send keeps no file (CID-32, LF-04). The file is
// bounded by the upload limit (413 over it) and gets the type its sender gave, else a binary one, and
// its name without any path.
//
// The platform's limit is known before the file arrives: a file part over it, or one for a platform
// without files, is refused as soon as it shows, without writing it whole to the disk (LF-05).
func (s *server) readConnectionUpload(r *http.Request, connectionID string) (form connectionForm, err error) {
	platformMax, platform, limitErr := s.Sends.FileLimit(r.Context(), connectionID)
	if limitErr != nil && !errors.Is(limitErr, connectors.ErrFilesUnsupported) {
		return form, limitErr
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return form, httpx.NewError(http.StatusBadRequest, dto.ErrorCodeInvalid, "malformed multipart body")
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return form, nil
		}
		if err != nil {
			return form, multipartError(err)
		}
		switch part.FormName() {
		case dto.MultipartMessageField:
			data, err := io.ReadAll(io.LimitReader(part, httpx.MaxJSONBody+1))
			if err != nil {
				return form, multipartError(err)
			}
			if len(data) > httpx.MaxJSONBody {
				return form, httpx.NewError(http.StatusRequestEntityTooLarge, dto.ErrorCodeTooLarge, "message part too large")
			}
			var req dto.SendToChatRequest
			if err := json.Unmarshal(data, &req); err != nil {
				return form, httpx.NewError(http.StatusBadRequest, dto.ErrorCodeInvalid, "malformed message part")
			}
			form.text, form.uploadIDs, form.asDocument, form.typing = req.Text, req.UploadIDs, req.AsDocument, req.Typing
		case dto.MultipartFileField:
			if form.file != nil {
				return form, errOneFile
			}
			if limitErr != nil {
				return form, limitErr // a platform without files
			}
			file := &connectors.SendFile{Name: filepath.Base(part.FileName()), Mime: part.Header.Get("Content-Type")}
			if file.Name == "." || file.Name == "/" {
				file.Name = "file"
			}
			if file.Mime == "" {
				file.Mime = "application/octet-stream"
			}
			if form.temp, file.Size, err = s.spool(part, platformMax); err != nil {
				var over *connectors.FileTooLargeError
				if errors.As(err, &over) {
					over.Platform = platform
				}
				return form, err
			}
			path := form.temp
			file.Open = func() (io.ReadCloser, error) { return os.Open(path) } // #nosec G304 G703 -- our own temporary file
			form.file = file
		}
		_ = part.Close()
	}
}

// spool writes a file part to a temporary file, at most the upload limit (413 over it) and the
// platform's limit platformMax when it is set (a *connectors.FileTooLargeError over it, read no
// further), and returns its path and size. Nothing is left behind when it fails.
func (s *server) spool(part io.Reader, platformMax int64) (string, int64, error) {
	var tmp *os.File
	var err error
	if s.Uploads != nil {
		tmp, err = s.Uploads.TempFile()
	} else {
		tmp, err = os.CreateTemp("", "partyline-send-*")
	}
	if err != nil {
		return "", 0, err
	}
	limit := s.Config.MaxUploadBytes
	if platformMax > 0 {
		limit = min(limit, platformMax)
	}
	n, err := io.Copy(tmp, io.LimitReader(part, limit+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		_ = os.Remove(tmp.Name())
		return "", 0, multipartError(err)
	case platformMax > 0 && n > platformMax:
		_ = os.Remove(tmp.Name())
		return "", 0, &connectors.FileTooLargeError{Max: platformMax}
	case n > s.Config.MaxUploadBytes:
		_ = os.Remove(tmp.Name())
		return "", 0, errUploadTooLarge
	}
	return tmp.Name(), n, nil
}

// writePlatformSend answers an AI's send through a connection: 201 when the platform took it, 202
// when it is still pending (CID-18) or queued behind earlier messages to its chat (TP-02c).
func writePlatformSend(w http.ResponseWriter, res dto.PlatformSendResult) {
	status := http.StatusCreated
	if res.Status != dto.PlatformSendStatusSent {
		status = http.StatusAccepted
	}
	httpx.WriteJSON(w, status, res)
}

// platformMessage returns the message id of the AI's own platform queue, one that arrived on a
// connection it operates, acknowledged or not. Another AI's messages are not found: nothing is revealed
// about queues that are not the caller's.
func (s *server) platformMessage(ctx context.Context, agentID, id string) (platform.Event, bool, error) {
	if s.Platform == nil {
		return platform.Event{}, false, nil
	}
	ev, err := s.Platform.Get(ctx, agentID, id)
	if errors.Is(err, platform.ErrNotFound) {
		return platform.Event{}, false, nil
	}
	return ev, err == nil, err
}

// isPlatformMessage tells whether id is a message of the AI's own platform queue.
func (s *server) isPlatformMessage(ctx context.Context, agentID, id string) (bool, error) {
	_, found, err := s.platformMessage(ctx, agentID, id)
	return found, err
}

// agentReact reacts to a message with one emoji (REACT-01). A message of the AI's own platform queue, one
// that arrived on a connection it operates, is reacted to on its platform, from the account (CID-33).
// Otherwise the reaction is stored as a message of kind reaction (text = emoji, reply_to = target) of the
// target's room; non-chat targets answer 422 "can only react to chat messages" (REACT-02).
func (s *server) agentReact(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	var req dto.ReactRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	id := r.PathValue("id")
	orig, err := s.agentTarget(r.Context(), p, id)
	if errors.Is(err, errMessageNotFound) {
		if ev, mine, perr := s.platformMessage(r.Context(), p.AgentID, id); perr != nil {
			return perr
		} else if mine {
			return s.reactOnConnection(w, r, p, ev, req.Emoji)
		}
	}
	if err != nil {
		return err
	}
	if orig.AuthorKind != string(dto.AuthorKindChat) {
		return errReactNotChat
	}
	emoji := strings.TrimSpace(req.Emoji)
	if !validation.OneEmoji(emoji) { // REACT-05
		return httpx.Invalid(map[string]string{"emoji": "must be one emoji"})
	}
	if !s.Agents.AllowPost(p.AgentID) {
		return errAgentRateLimited
	}
	m, err := s.Rooms.Post(r.Context(), p, orig.RoomID, rooms.PostInput{
		Kind: dto.MessageKindReaction, Text: emoji, ReplyTo: orig.ID, SessionLabel: s.sessionLabel(r, p),
	})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, agentPosted(m))
	return nil
}

// errReadOneChat refuses a mark_read that names messages of several chats (TP-04a).
var errReadOneChat = httpx.Invalid(map[string]string{"message_ids": "must be messages of one chat of a connection"})

// agentMarkRead marks messages that arrived on a connection the AI operates read on the platform (TP-04a):
// 1 to 100 message_ids of the AI's own queue, all of one chat. A message_id that is not one of them is 404;
// messages of several chats are 422; a platform without read receipts (or a chat where it has none) is 422
// unsupported with why; a platform that refuses is 502.
func (s *server) agentMarkRead(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	var req dto.MarkPlatformReadRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if len(req.MessageIDs) == 0 || len(req.MessageIDs) > connectors.MaxMarkRead {
		return httpx.Invalid(map[string]string{"message_ids": fmt.Sprintf("must name 1 to %d messages", connectors.MaxMarkRead)})
	}
	if s.Platform == nil || s.Sends == nil {
		return errMessageNotFound
	}
	var in connectors.ReadInput
	for _, id := range req.MessageIDs {
		ev, err := s.Platform.Get(r.Context(), p.AgentID, strings.TrimSpace(id))
		if errors.Is(err, platform.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, dto.ErrorCodeNotFound, "message not found: "+id+" (mark_read takes messages from your connections)")
		}
		if err != nil {
			return err
		}
		if in.ConnectorID == "" {
			in = connectors.ReadInput{AgentID: p.AgentID, ConnectorID: ev.ConnectionID, ChatID: ev.ChatID}
		}
		if ev.ConnectionID != in.ConnectorID || ev.ChatID != in.ChatID {
			return errReadOneChat
		}
		in.Items = append(in.Items, connectors.ReadItem{ID: ev.ID, ExternalID: ev.ExternalID, SenderID: ev.SenderID, FromSelf: ev.FromSelf})
	}
	n, err := s.Sends.MarkRead(r.Context(), in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, dto.MarkPlatformReadResult{Marked: n})
	return nil
}

// agentSetPresence shows the account of a connection the AI operates available or unavailable (TP-03b). An
// available account falls back to unavailable after connectors.PresenceIdle without a send. A state other
// than available or unavailable is 422; a platform without presence, or one that cannot set this state
// (WhatsApp cannot go unavailable through evolution-go), is 422 unsupported with why.
func (s *server) agentSetPresence(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	var req dto.SetPresenceRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.State != dto.PresenceAvailable && req.State != dto.PresenceUnavailable {
		return httpx.Invalid(map[string]string{"state": "must be available or unavailable"})
	}
	if s.Sends == nil {
		return access.ErrNotFound
	}
	connectionID := r.PathValue("id")
	if err := s.Connectors.Require(r.Context(), p, connectionID, dto.LevelUse); err != nil {
		return err // access.ErrNotFound: the AI is no member of its organization (or it does not exist)
	}
	available := req.State == dto.PresenceAvailable
	if err := s.Sends.SetPresence(r.Context(), p.AgentID, connectionID, available); err != nil {
		return err
	}
	res := dto.SetPresenceResult{State: req.State}
	if available {
		res.FallbackSeconds = int(connectors.PresenceIdle / time.Second)
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}
