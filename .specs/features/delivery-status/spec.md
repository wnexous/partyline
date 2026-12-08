# Delivery status

An AI that sends through a WhatsApp connection got "sent" from the tool and nothing after. WhatsApp
can accept a message on its server (one tick) and never deliver it to the person's phone: evolution-go
reports success even when it could not encrypt the message for any of the recipient's devices (a new
contact whose prekeys WhatsApp refused). The AI could not tell such a message from a delivered one.

evolution-go sends, on the WebSocket, an event `Receipt` for messages the account sent, when the
instance is subscribed to `READ_RECEIPT`. Its `data` is whatsmeow's `events.Receipt` (fields `Chat`,
`Sender`, `IsFromMe`, `IsGroup`, `MessageIDs`, `Timestamp`, `Type`, ...) and the envelope carries
`state`: `Delivered` (a device of the recipient got it) or `Read` (the person read it); `ReadSelf` is the
account's own read of a chat and carries nothing about a send. Other receipt types are not sent. The
receipt's `Chat` may be the recipient's LID (`<n>@lid`) even when the message was sent to a phone JID,
so a receipt names its messages by their ids only.

## Requirements

1. WHEN a WhatsApp connection subscribes its instance to its events (CH-10) THEN the subscription SHALL
   also hold `READ_RECEIPT`, keeping the other events of the instance as they are. (DS-01)
2. WHEN a `Receipt` event with state `Delivered` or `Read` arrives for the connection's instance THEN the
   connector SHALL report, for each of its message ids, that the message was delivered or read; any
   other state, and a receipt of another instance, SHALL be ignored. (DS-02)
3. WHEN the AI sends a message (text or file) through a connection whose history is kept (CH-01) THEN
   its kept message SHALL have the status `sent`; WHEN a receipt says that message (matched by the
   connection and the platform message id, never by chat) was delivered or read THEN the status SHALL
   become `delivered` or `read`. A status SHALL never go back (`read` stays `read` when a late
   `Delivered` arrives). A message the account typed on the phone (from_self) SHALL take receipts the
   same way. A message of another sender SHALL have no status. (DS-03)
4. WHEN the AI reads the history of a chat (API `GET` history of a chat, the channel tools `history` /
   `fetch_history` for a connection's chat) THEN each message with a status SHALL show it: the API field
   `status` (`sent`, `delivered`, `read`, omitted when none), and in the text the channel tools print, a
   short mark after the time (`[sent]`, `[delivered]`, `[read]`). Connections of Telegram, Discord and
   webhooks have no receipts: their messages carry no status. (DS-04)
5. WHEN a message the AI sent through a WhatsApp connection to a DM (not a group) is still not delivered
   10 minutes after the platform took it THEN the AI operating the connection SHALL get one system
   notice, through the way it already gets notices of its connections, naming the connection, the chat
   (its title, or the masked number) and the message id, and saying that WhatsApp took the message but
   no phone of the person got it yet: the person's phone may be off, or WhatsApp could not reach them
   (a new contact sometimes needs the first message from the phone). One notice per message, never
   repeated; a message delivered or read in those 10 minutes gives none, including a receipt that came
   before the send returned (the caption of a file is delivered while the file still uploads): such a
   receipt is remembered for 10 minutes and also gives the kept message its status. This works whether or not
   the connection keeps its history. What is waiting lives in memory: a restart forgets it (no notice
   for those messages), and at most 1000 messages per connection are watched (the oldest dropped
   first). (DS-05)
6. The receipts SHALL NOT be delivered to the AI as messages, nor change rooms, unread counts or the
   delivery of messages. (DS-06)

Tests: whatsapp connector (receipt parsing, subscription), store (status never goes back, match by id),
API history field, channel history text, the 10-minute notice with a fake clock (sent, delivered in time:
no notice; not delivered: one notice; group: none; restart-free memory bound).

## Out of scope

- The web app: there is no chat history view yet, so there is nothing there to show a status in. When
  one is built it reads the API field above; this feature adds no web view.
- `played` (a voice note was listened to): evolution-go does not send it.
- Status of messages in group chats beyond "delivered to someone" / "read by someone".
- Fixing the undelivered send itself: it is a bug of the whatsmeow version inside evolution-go (the
  prekey fetch of a new contact answered 400), fixed by updating evolution-go, outside Partyline.
