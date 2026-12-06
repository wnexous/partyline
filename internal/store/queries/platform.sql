-- name: InsertPlatformItem :one
-- CID-26: a platform message of one chat of one connection queues once; a repeat conflicts with
-- the dedupe index and returns no row. A message without a platform id never conflicts. reply_to,
-- quoted and quoted_from_self tell the message it quotes (QC-01..QC-03).
INSERT INTO platform_items (id, agent_id, connector_id, chat_id, external_id, sender_id, sender_name,
                            trusted, from_self, kind, text, received_at, reply_to, quoted, quoted_from_self)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (connector_id, chat_id, external_id) WHERE external_id <> '' DO NOTHING
RETURNING seq;

-- name: InsertPlatformAttachment :exec
INSERT INTO platform_attachments (id, item_id, sha256, name, mime, size, status)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: CountUnackedPlatformItems :one
SELECT COUNT(*) FROM platform_items WHERE agent_id = ? AND acked_at IS NULL;

-- name: DeleteUnackedPlatformItemsOverCap :execrows
-- CID-11: an AI keeps its newest cap unacked items; the older ones are deleted and the caller
-- counts them as dropped.
DELETE FROM platform_items WHERE id IN (
    SELECT o.id FROM platform_items o
    WHERE o.agent_id = sqlc.arg(agent_id) AND o.acked_at IS NULL
      AND o.seq <= COALESCE((SELECT k.seq FROM platform_items k
                             WHERE k.agent_id = sqlc.arg(agent_id) AND k.acked_at IS NULL
                             ORDER BY k.seq DESC LIMIT 1 OFFSET sqlc.arg(cap)), 0)
);

-- name: AddPlatformDropped :exec
UPDATE agents SET platform_dropped = platform_dropped + sqlc.arg(n) WHERE id = sqlc.arg(agent_id);

-- name: GetPlatformDropped :one
SELECT platform_dropped FROM agents WHERE id = ?;

-- name: ResetPlatformDropped :exec
UPDATE agents SET platform_dropped = 0 WHERE id = ?;

-- name: ListUnackedPlatformItems :many
-- CID-08: the unacknowledged items of an AI after a seq, oldest first, with the chat and the
-- platform they came from.
SELECT sqlc.embed(i), c.title AS chat_title, c.kind AS chat_kind, k.kind AS platform
FROM platform_items i
JOIN chats c ON c.id = i.chat_id
JOIN connectors k ON k.id = i.connector_id
WHERE i.agent_id = sqlc.arg(agent_id) AND i.acked_at IS NULL AND i.seq > sqlc.arg(after_seq)
ORDER BY i.seq
LIMIT sqlc.arg(limit);

-- name: GetPlatformItemForAgent :one
-- An item of the AI, acknowledged or not (a reply targets it until the purge removes it).
SELECT sqlc.embed(i), c.title AS chat_title, c.kind AS chat_kind, k.kind AS platform
FROM platform_items i
JOIN chats c ON c.id = i.chat_id
JOIN connectors k ON k.id = i.connector_id
WHERE i.id = sqlc.arg(id) AND i.agent_id = sqlc.arg(agent_id);

-- name: GetPlatformAttachmentForAgent :one
-- CID-09: a file of an item the AI holds, acknowledged or not (the rows stay 24 hours after the
-- ack); an AI downloads the files of its own queue only.
SELECT a.* FROM platform_attachments a
JOIN platform_items i ON i.id = a.item_id
WHERE a.id = sqlc.arg(id) AND i.agent_id = sqlc.arg(agent_id);

-- name: ListPlatformAttachmentsForItems :many
SELECT * FROM platform_attachments WHERE item_id IN (sqlc.slice(item_ids)) ORDER BY item_id, id;

-- name: AckPlatformItem :execrows
-- CID-09: the text goes at once, and with it the preview of the message it quotes (QC-05); the row
-- and its files stay until the purge. Only the item's own AI acknowledges it, and only once.
UPDATE platform_items SET acked_at = sqlc.arg(acked_at), text = '', quoted = ''
WHERE id = sqlc.arg(id) AND agent_id = sqlc.arg(agent_id) AND acked_at IS NULL;

-- name: MovePlatformItems :execrows
-- CID-05: every item of the connection, acknowledged or not, goes to the new operator.
UPDATE platform_items SET agent_id = sqlc.arg(agent_id)
WHERE connector_id = sqlc.arg(connector_id) AND agent_id <> sqlc.arg(agent_id);

-- name: ListExpiredUnackedPlatformItems :many
-- CID-10: unacknowledged items received at or before the cutoff, oldest first.
SELECT id, agent_id FROM platform_items
WHERE acked_at IS NULL AND received_at <= sqlc.arg(cutoff)
ORDER BY seq
LIMIT sqlc.arg(limit);

-- name: ListExpiredAckedPlatformItems :many
-- CID-09: items acknowledged at or before the cutoff, oldest first.
SELECT id FROM platform_items
WHERE acked_at IS NOT NULL AND acked_at <= CAST(sqlc.arg(cutoff) AS INTEGER)
ORDER BY seq
LIMIT sqlc.arg(limit);

-- name: ListPlatformAttachmentSHAs :many
-- The blobs the files of these items use (files without a blob have an empty hash).
SELECT DISTINCT sha256 FROM platform_attachments WHERE item_id IN (sqlc.slice(item_ids)) AND sha256 <> '';

-- name: DeletePlatformItems :execrows
-- Deletes the items with their files (the rows cascade).
DELETE FROM platform_items WHERE id IN (sqlc.slice(item_ids));

-- name: CountPlatformAttachmentsBySHA :one
SELECT COUNT(*) FROM platform_attachments WHERE sha256 = ?;

-- name: CountUnackedPlatformItemsByConnector :many
-- CID-23: how many items of each connection wait for their AI's session.
SELECT connector_id, COUNT(*) AS queued FROM platform_items
WHERE acked_at IS NULL AND connector_id IN (sqlc.slice(connector_ids))
GROUP BY connector_id;

-- name: PlatformItemExists :one
-- CID-26: whether the platform message of the chat is queued or was acknowledged less than a day
-- ago; a message without a platform id is never a repeat.
SELECT EXISTS (
    SELECT 1 FROM platform_items
    WHERE connector_id = ? AND chat_id = ? AND external_id = ? AND external_id <> ''
);

-- name: FindChatPlatformItemByExternalID :one
-- QC-01, QC-03: the item of the chat of the connection that the platform knows by this id, queued or
-- acknowledged and not yet purged; a message without a platform id is never one.
SELECT id, from_self FROM platform_items
WHERE connector_id = ? AND chat_id = ? AND external_id = ? AND external_id <> '';

-- name: ListUnreadPlatformItemsThrough :many
-- TP-04b: the messages of the chat in the AI's queue, up to and including the one at seq, that people
-- wrote (not the account itself), that have a platform id and that Partyline has not marked read yet,
-- newest first. Reactions, edits and deletes are no messages to mark.
SELECT id, external_id, sender_id FROM platform_items
WHERE agent_id = sqlc.arg(agent_id) AND chat_id = sqlc.arg(chat_id) AND seq <= sqlc.arg(seq)
  AND from_self = 0 AND external_id <> '' AND marked_read = 0
  AND kind NOT IN ('reaction', 'edit', 'revoke')
ORDER BY seq DESC
LIMIT sqlc.arg(limit);

-- name: MarkPlatformItemsRead :exec
-- TP-04: Partyline marked these items read on the platform.
UPDATE platform_items SET marked_read = 1 WHERE id IN (sqlc.slice(ids));
