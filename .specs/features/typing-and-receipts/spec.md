# Typing, Pacing, Presence and Read Receipts

## Problem Statement

What an AI sends through a WhatsApp connection feels robotic: messages arrive instantly and in bursts,
the chat never shows "typing…", the account never shows online and nothing gets blue ticks. A person
talking to the account notices at once.

## Goals

- [ ] A text through a connection can be preceded by "typing…" for as long as a person would take.
- [ ] Messages to one chat go out one after the other, in the order the AI sent them, never in a burst,
      and a slow chat does not hold up the others.
- [ ] The account shows online while the AI is writing and does not stay online afterwards, as far as the
      platform lets Partyline say so.
- [ ] An AI can give blue ticks, and a connection can give them by itself when the AI answers.
- [ ] Existing installs behave exactly as before: every new setting is off by default.

## Out of Scope

| Feature | Reason |
| --- | --- |
| Patching evolution-go | The connector uses its stock API; what it lacks is listed below (TP-03, TP-04) |
| Read receipts in WhatsApp groups | evolution-go's `/message/markread` names the chat as the sender: right in a DM, wrong in a group |
| Presence on Telegram and Discord | Telegram bots have none; a Discord bot's gateway presence is not what a person reads as "online" in a chat |
| Typing before a reaction, a question's buttons in a room, room messages | Rooms are not a platform chat; a reaction is not a message |

## Decisions

- **Typing on WhatsApp uses `POST /message/presence`, not the `delay` field of `/send/*`.** In
  evolution-go 0.7.3 `SendMessage` (pkg/sendMessage/service/send_service.go) sends composing, sleeps and
  sends paused when `delay` is set, but it never marks the account available, does not make the JID
  canonical and does not refresh the indicator. WhatsApp only forwards a chat state while the sender is
  available, and evolution-go marks the account unavailable on connect unless `alwaysOnline` is set
  (whatsmeow.go, `events.Connected`), so that path shows nothing on a default instance.
  `ChatPresence` (pkg/message/service/message_service.go) marks the account available first, sends the
  state to the canonical JID, refreshes it every 5 s, blocks for `delay` (at most 60 s) and then sends
  paused. Partyline calls it with `{"number","state":"composing","isAudio","delay"}` and sends the
  message without `delay` once it returns.
- **evolution-go has no endpoint that sets the account's presence.** Its routes (pkg/routes/routes.go)
  have none; `SendPresence(available)` happens only inside `ChatPresence`, and `SendPresence(unavailable)`
  only in the event handlers when the number (re)connects with `alwaysOnline` off. Partyline marks the
  account available through `ChatPresence` (state `paused` to the account's own number, which shows
  nothing to anyone). It cannot mark it unavailable: `/instance/reconnect` would, as a side effect, but it
  restarts the WhatsApp session (a 2 s pause, status "Reconnecting"), which is no fit for an idle timer.
  The WhatsApp connector answers unavailable as unsupported until evolution-go has such a call. The
  consequence is documented next to the setting: once Partyline showed typing, the number stays
  "available" until evolution-go reconnects it, and while it is available WhatsApp sends no push
  notifications to the phone of that number (comment in whatsmeow.go, `events.Connected`).
- **A tool call waits for its message up to 15 s** (`connectors.QueueWait`), so in the common case the AI
  is told "sent" as before. A text that waits longer (several messages queued to one chat, each with its
  typing time) is answered `queued`: it stays in the outbox and goes out in order; the AI must not send it
  again. A file waits for its own attempt however long it takes, because a file is never kept (CID-32).

## Requirements

### TP-01 Typing

1. WHERE a send through a connection has typing on THEN before its text goes out Partyline SHALL show
   "typing" in the chat for 50 ms per character of the text, at least 1 s and at most 6 s
   (`connectors.TypingFor`); before an audio file (an `audio/*` file not sent as a document) "recording"
   for 3 s (`connectors.RecordingTime`); before any other file "typing" for the length of its caption, at
   least 1 s. Every attempt of a send that is retried types again. A typing indicator that fails is no
   failure of the send: the message still goes out. (TP-01a)
2. The connection setting `typing` (connectors column, default off) SHALL decide whether a send types;
   the admins of the connection's organization change it with `PATCH /api/v1/connectors/{id}` and on the
   connection's page of the web app. `reply`, `send_message` and `send_file` SHALL take an optional boolean
   `typing` that overrides the setting for that call; the answer of a send stores the choice, so its
   retries follow it. (TP-01b)
3. Typing SHALL be an optional connector capability (`connectors.Typist`): WhatsApp calls
   `POST /message/presence` (above) and returns when it does; Telegram sends `sendChatAction` (`typing`, or
   `record_voice`) every 4 s for the duration; Discord triggers typing every 8 s for the duration. A
   connector without it (the webhook) neither shows anything nor waits. (TP-01c)

### TP-02 Pacing

4. WHEN an AI sends several messages to the same chat of a connection THEN they SHALL go out one at a time,
   in the order the AI sent them, each after its own typing time; a send to another chat SHALL not wait for
   them (one lane per chat, `connectors.Sends`). (TP-02a)
5. WHEN a send to a chat comes while an earlier send to that chat is still waiting for a retry THEN it SHALL
   not overtake it: a text is kept pending behind it ("waiting for an earlier message to this chat") and the
   worker sends both in order; a file, which is never kept, fails at once with the same reason. The worker
   retries only the oldest unfinished send of each chat and retries different chats at the same time.
   (TP-02b)
6. WHEN a text send has not been attempted within `QueueWait` (15 s) THEN the API SHALL answer 202 with
   status `queued` and the tools SHALL say "queued: … do not send it again"; the send then goes out in
   order. A send left in flight by a restart is sent again in order (CID-18). (TP-02c)

### TP-03 Presence

7. WHEN Partyline shows typing or sends on a connection whose `typing` setting or send has typing on, and
   the connector can set presence (`connectors.Presencer`) THEN Partyline SHALL mark the account available
   first, unless it already did and the idle window has not passed. WHEN 3 minutes (`connectors.PresenceIdle`)
   pass without an outbound send on that connection THEN Partyline SHALL mark the account unavailable, but
   only if Partyline itself marked it available. (TP-03a)
8. The tool `set_presence` (connection, state `available` or `unavailable`) SHALL set the account's
   presence through `POST /api/v1/agent/connections/{id}/presence`; an explicit `available` also falls back
   to unavailable after the idle window. A platform without presence, and WhatsApp's unavailable (above),
   SHALL be answered 422 `unsupported` with the reason. (TP-03b)

### TP-04 Read receipts

9. The tool `mark_read` (`message_ids`: one or more message_ids of messages from one chat of a connection
   the AI operates) SHALL mark them read on the platform through
   `POST /api/v1/agent/messages/read`: WhatsApp calls `POST /message/markread {"id":[…],"number":<chat>}`
   with the platform ids. The account's own messages are skipped. Messages of several chats are a 422; an
   unknown message_id is a 404. Telegram, Discord and the webhook SHALL be answered 422 `unsupported`
   ("<platform> has no read receipts"), and so SHALL a WhatsApp group ("direct chats only"). (TP-04a)
10. WHERE the connection setting `read_receipts` (default off) is on THEN a `reply` to a message from the
    connection SHALL first mark that message and the earlier messages of its chat that Partyline has not
    marked read yet (at most 50, newest first) read, as `mark_read` does. A failure is logged and does not
    stop the reply. (TP-04b)

### TP-05 Docs

11. README.md and README.pt-BR.md, docs/agents.md and docs/api.md SHALL describe the settings, the tools,
    the `typing` argument, the `queued` answer and the notification caveat of presence. (TP-05)

## Requirement Traceability

| ID | Code | Tests | Status |
| --- | --- | --- | --- |
| TP-01a | `internal/connectors/typing.go` (`TypingFor`, `typingOf`), `internal/connectors/sends.go` (`attempt`, `typing`) | `internal/connectors/typing_test.go` `TestTypingFor`, `TestTypingOfFiles`; `internal/connectors/sends_typing_test.go` `TestSendTypesBeforeTheText`, `TestTypingFailureStillSends`, `TestRetryTypesAgain` | Implemented |
| TP-01b | migration `0043_typing_and_receipts.sql`, `internal/connectors/service.go` (`UpdateInput.Typing`), `internal/api/dto/connectors.go`, `internal/api/agent_handlers.go`, `internal/channel/tools.go`, `internal/channel/sendfile.go`, `web/src/pages/connections/ui/connector-page.tsx` | `internal/store/typing_receipts_migration_test.go` `TestTP01Migration0043AddsTheSettingsOff`; `internal/connectors/sends_typing_test.go` `TestPerCallTypingOverridesTheSetting`; `internal/api/typing_receipts_test.go` `TestTypingSettingsDefaultOffAndPatch`, `TestSendTypingArgument`; `internal/channel/typing_receipts_test.go` `TestTypingArgumentInTheSchemas`, `TestToolsPassTyping`; `web/src/routes/_app/orgs/org-connections.test.tsx` "TP-01b, TP-04b" | Implemented |
| TP-01c | `internal/connectors/connector.go` (`Typist`), `internal/connectors/manager.go` (`Typing`), `internal/connectors/typing.go` (`KeepShowing`), `internal/connectors/whatsapp/presence.go`, `internal/connectors/telegram/typing.go`, `internal/connectors/discord/typing.go` | `internal/connectors/whatsapp/presence_test.go` `TestTypingCallsChatPresence`, `TestTextAfterTypingHasNoDelay`; `internal/connectors/telegram/typing_test.go` `TestTypingSendsChatActions`; `internal/connectors/discord/typing_test.go` `TestTypingTriggersTyping`; `internal/connectors/typing_test.go` `TestKeepShowing`; `internal/connectors/sends_typing_test.go` `TestNoTypingOnAPlatformWithout` | Implemented |
| TP-02a | `internal/connectors/lanes.go`, `internal/connectors/sends.go` (`Send`, `inTurn`) | `internal/connectors/typing_test.go` `TestLanesKeepTheOrderOfAChat`; `internal/connectors/sends_typing_test.go` `TestSendsToOneChatGoInOrder`, `TestOtherChatsDoNotWait` | Implemented |
| TP-02b | `internal/connectors/sends.go` (`blocked`, `Flush`, `drain`), `internal/store/queries/platform_sends.sql` (`ListDuePlatformSends`, `NextDuePlatformSendOfChat`, `CountEarlierOpenPlatformSends`, `DeferPlatformSend`) | `internal/connectors/sends_typing_test.go` `TestSendWaitsBehindAPendingOne`, `TestFileBehindAPendingSendFails`, `TestFlushRetriesChatsInOrder` | Implemented |
| TP-02c | `internal/connectors/sends.go` (`QueueWait`), `internal/api/agent_handlers.go` (`writePlatformSend`), `internal/channel/receipts.go` (`queuedNote`), `internal/channel/tools.go` (`platformSent`) | `internal/connectors/sends_typing_test.go` `TestLongQueueAnswersQueued`; `internal/channel/typing_receipts_test.go` `TestToolSaysQueued` | Implemented |
| TP-03a | `internal/connectors/presence.go`, `internal/connectors/sends.go` (`attempt`, `Run`), `internal/app/app.go` | `internal/connectors/presence_test.go` `TestPresenceIdleFallback`, `TestPresenceFallsBackOnlyWhenPartylineMadeItAvailable`, `TestPresenceFallbackWhenThePlatformCannot`, `TestSendsMarkTheAccountAvailableFirst` | Implemented (WhatsApp: available only, see Decisions) |
| TP-03b | `internal/connectors/receipts.go` (`SetPresence`), `internal/connectors/whatsapp/presence.go` (`SetPresence`), `internal/api/agent_handlers.go` (`agentSetPresence`), `internal/channel/receipts.go` | `internal/connectors/presence_test.go` `TestPresenceExplicit`, `TestSetPresenceThroughSends`; `internal/connectors/whatsapp/presence_test.go` `TestSetPresence`, `TestSetPresenceWithoutTheNumber`; `internal/api/typing_receipts_test.go` `TestSetPresenceEndpoint`; `internal/channel/typing_receipts_test.go` `TestToolSetPresence`; `internal/connectors/telegram/typing_test.go`, `internal/connectors/discord/typing_test.go` (no presence) | Implemented |
| TP-04a | `internal/connectors/receipts.go` (`MarkRead`), `internal/connectors/whatsapp/presence.go` (`MarkRead`), `internal/api/agent_handlers.go` (`agentMarkRead`), `internal/channel/receipts.go` | `internal/connectors/receipts_test.go` `TestMarkReadSendsTheReceipt`, `TestMarkReadRefusals`; `internal/connectors/whatsapp/presence_test.go` `TestMarkReadInADirectChat`, `TestMarkReadFailure`; `internal/api/typing_receipts_test.go` `TestMarkReadEndpoint`; `internal/channel/typing_receipts_test.go` `TestToolMarkRead` | Implemented |
| TP-04b | `internal/connectors/receipts.go` (`MarkReadThrough`), `internal/api/agent_handlers.go` (`replyOnConnection`) | `internal/connectors/receipts_test.go` `TestMarkReadThrough`; `internal/api/typing_receipts_test.go` `TestReplyMarksReadWhenOn`; `internal/channel/typing_receipts_test.go` `TestToolReplyMarksReadWhenOn`; web "TP-04b: saves read receipts on" | Implemented |
| TP-05 | README.md, README.pt-BR.md, docs/agents.md, docs/api.md, `internal/channel/instructions.go` (`mannersNote`) | `internal/channel/typing_receipts_test.go` `TestInstructionsNameTypingAndReceipts`; review | Implemented |
