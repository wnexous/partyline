-- Typing, pacing, presence and read receipts (typing-and-receipts feature, TP-01..TP-04). Additive
-- (AD-012): every existing connection keeps both settings off and behaves as before.

-- TP-01b: whether a send through the connection shows "typing" (or "recording") in the chat first, for a
-- time that grows with the text. A send may override it (the typing argument of the tools).
ALTER TABLE connectors ADD COLUMN typing BOOLEAN NOT NULL DEFAULT 0 CHECK (typing IN (0, 1));
-- TP-04b: whether a reply to a message from the connection marks it, and the earlier messages of its chat,
-- read on the platform (blue ticks on WhatsApp).
ALTER TABLE connectors ADD COLUMN read_receipts BOOLEAN NOT NULL DEFAULT 0 CHECK (read_receipts IN (0, 1));

-- TP-01b: whether this send types before it goes out, the setting of the connection or the AI's choice
-- when it sent it; its retries follow it.
ALTER TABLE platform_sends ADD COLUMN typing BOOLEAN NOT NULL DEFAULT 0 CHECK (typing IN (0, 1));
-- TP-02b: the sends of one chat that are not over, oldest first.
CREATE INDEX platform_sends_chat_open ON platform_sends (chat_id, id) WHERE status IN ('pending', 'sending');

-- TP-04: Partyline marked the item read on the platform (mark_read, or a reply while read_receipts is on),
-- so a later reply does not mark it again.
ALTER TABLE platform_items ADD COLUMN marked_read BOOLEAN NOT NULL DEFAULT 0 CHECK (marked_read IN (0, 1));
