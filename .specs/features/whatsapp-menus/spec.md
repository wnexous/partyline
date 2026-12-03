# WhatsApp menus

Business bots on WhatsApp send interactive messages (lists, buttons, templates with buttons, native flow
messages). Partyline delivered them as `(unsupported message: listMessage)`, so an AI could not read the
menu or its options and the conversation stalled.

## Requirements

1. WHEN a WhatsApp message is a listMessage, buttonsMessage, interactiveMessage (native flow) or
   templateMessage THEN the connector SHALL deliver it as `kind="text"` whose text names its title, body
   and footer, then each option (under its section, when it has one) with the id the bot gave it, or what a
   link, call or copy button points to; at most 50 options, then how many more. Envelopes (view once,
   ephemeral) are opened as for any message. (WAM-01)
2. WHEN a WhatsApp message answers a menu (listResponseMessage, buttonsResponseMessage,
   templateButtonReplyMessage, interactiveResponseMessage) THEN it SHALL be delivered as
   `Chose: <title> [id: <id>]`. (WAM-01)
3. WHEN a message quotes a menu THEN its quote SHALL show the menu's text. (WAM-01)

Tests: internal/connectors/whatsapp/interactive_test.go.

## Out of scope (follow-up WAM-02)

Answering with the selection itself (a listResponseMessage that names the row id). evolution-go has no
endpoint that sends one; it needs a patch to the evolution-go build. Until then an AI answers with the
option's title as text.
