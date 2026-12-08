# Large files to WhatsApp by link

The WhatsApp connector sends a file to evolution-go as base64 inside the JSON body of `POST /send/media`
(field `url`, which evolution-go also accepts as base64). base64 makes the body a third larger, and a
proxy in front of evolution-go often caps request bodies (Cloudflare: 100 MB), so a file over about 70 MB
never reaches it: the send fails with 413 (PR-02). evolution-go also accepts in `url` a link it downloads
itself (an `http.Get`, whole file read into memory), and proxies do not cap what is downloaded.

## Requirements

1. WHEN a WhatsApp connection sends a file larger than `PARTYLINE_WHATSAPP_LINK_FILES_MB` (default 48;
   0 turns links off) AND the server's public URL is https or the private-network rules allow evolution-go
   to reach it THEN the connector SHALL send `/send/media` with `url` set to a link to that file served by
   Partyline, instead of the base64 content; every other field stays as today. A file at or under the
   limit SHALL go as base64, as today. (LFL-01)
2. The link SHALL be an unguessable one-time token under the server's public URL (e.g.
   `/api/v1/hooks/outfiles/{token}`, token from crypto/rand, at least 128 bits), registered in memory for
   that send only. It SHALL serve the file (`Content-Type` its MIME type, `Content-Length` its size,
   `Content-Disposition` with its name) by opening it through the file's own `Open`, so nothing new is
   stored on disk. It SHALL answer 404 to an unknown token, and SHALL stop working as soon as the send
   returns (taken, refused or failed) or 30 minutes after it was made, whichever comes first. A token
   SHALL be served to at most 2 downloads (evolution-go may retry once); a third answers 404. (LFL-02)
3. The route SHALL need no session (evolution-go has none), SHALL not be listed or logged with its
   token, and SHALL count in the server's existing limits for hook routes if there are any. (LFL-03)
4. WHEN evolution-go cannot download the link (it answers an error naming the URL or a download failure)
   THEN the send SHALL fail as a platform refusal (422 platform_refused, PR-01) whose text says the
   platform could not fetch the file from Partyline, so the AI may try again; it SHALL NOT be reported as
   "may have been delivered". (LFL-04)
5. The timeout of the send call SHALL allow for evolution-go downloading then uploading a large file:
   at least the timeout the uploads client already uses for base64 sends. (LFL-05)
6. Docs: README (EN and pt-BR) row for `PARTYLINE_WHATSAPP_LINK_FILES_MB`; docs/api.md or the agents
   guide sentence that WhatsApp files above the limit are fetched by evolution-go from Partyline, so
   evolution-go must reach the server's public URL. (LFL-06)

Tests: whatsapp connector (a file over the limit sends a link, under the limit base64; the fake
evolution-go downloads the link and gets the exact bytes; link dead after the send returns; unknown
token 404; third download 404; limit 0 = always base64; fetch failure -> refused), the route
(no session needed, headers), config parsing of the new variable.

## Out of scope

- Raising proxy limits or routing Partyline to evolution-go over a private network: not needed with
  links. Changing a connection's base_url deletes the identities linked through it (S5).
- Telegram and Discord: they have their own limits and upload paths.
