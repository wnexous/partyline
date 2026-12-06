package store

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// TP-01b, TP-04 (data): migration 0043 is additive. A connection of before the upgrade neither types nor
// marks messages read, a send of before it does not type, and no queued item counts as marked read.
func TestTP01Migration0043AddsTheSettingsOff(t *testing.T) {
	ctx := context.Background()
	e := &schemaEnv{t: t, s: openMigratedBefore(t, "0043")}
	e.must(`INSERT INTO users (id, username, password_hash, role, created_at) VALUES ('u1', 'alice', 'x', 'member', 1)`)
	e.must(`INSERT INTO agents (id, owner_id, name, created_at) VALUES ('a1', 'u1', 'atlas', 1)`)
	e.must(`INSERT INTO connectors (id, owner_id, kind, name, created_at, updated_at) VALUES ('k1', 'u1', 'whatsapp', 'wa', 1, 1)`)
	e.must(`INSERT INTO chats (id, connector_id, external_id, created_at) VALUES ('c1', 'k1', '42', 1)`)
	e.must(`INSERT INTO platform_sends (id, connector_id, chat_id, agent_id, next_attempt_at, created_at, updated_at) VALUES ('s1', 'k1', 'c1', 'a1', 1, 1, 1)`)
	e.must(`INSERT INTO platform_items (id, agent_id, connector_id, chat_id, received_at) VALUES ('i1', 'a1', 'k1', 'c1', 1)`)

	require.NoError(t, e.s.applyMigration(ctx, "0043_typing_and_receipts.sql"))

	require.Equal(t, 1, e.count(`SELECT COUNT(*) FROM connectors WHERE typing = 0 AND read_receipts = 0`), "both off after the upgrade")
	require.Equal(t, 1, e.count(`SELECT COUNT(*) FROM platform_sends WHERE typing = 0`))
	require.Equal(t, 1, e.count(`SELECT COUNT(*) FROM platform_items WHERE marked_read = 0`))
	_, err := e.s.write.ExecContext(ctx, `UPDATE connectors SET typing = 2 WHERE id = 'k1'`)
	require.Error(t, err, "a boolean")
}
