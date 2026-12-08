-- Delivery status of what a connection sent (delivery-status feature, DS-03). Additive (AD-012): every
-- kept message starts with no status, and only messages the account itself sent on a platform that
-- reports delivery receipts get one: sent when the platform took it, delivered when a device of the
-- person got it, read when they read it. A status never goes back: a late Delivered leaves a Read.
ALTER TABLE chat_history ADD COLUMN status TEXT NOT NULL DEFAULT '' CHECK (status IN ('', 'sent', 'delivered', 'read'));

-- A receipt names its messages by platform id only (WhatsApp may name the chat by LID even when the
-- message went to a phone JID), so a status is matched by the connection and that id (DS-03).
CREATE INDEX chat_history_external ON chat_history (connector_id, external_id) WHERE external_id <> '';
