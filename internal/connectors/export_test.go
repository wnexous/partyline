package connectors

// SetSecretValues makes m read a kind's secret values with f, so a test can make that call panic.
func SetSecretValues(m *Manager, f func(Kind, Config) []string) {
	m.secretValues = f
}

// SentIDsLen returns how many ids the registry holds.
func SentIDsLen(s *SentIDs) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.ids)
}

// QueuedSends returns how many sends hold or wait for the chat's lane (TP-02a).
func QueuedSends(s *Sends, chatID string) int { return s.lanes.queued(chatID) }
