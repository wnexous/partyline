package config

import (
	"log/slog"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/connectors/safehttp"
	"github.com/wnexous/partyline/internal/memlimit"
	"github.com/wnexous/partyline/internal/settings"
)

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(nil))
	require.NoError(t, err)
	require.Equal(t, ":8080", cfg.Addr)
	require.Equal(t, "/data", cfg.DataDir)
	require.Equal(t, "http://localhost:8080", cfg.PublicURL.String())
	require.Empty(t, cfg.SecretKey)
	require.Equal(t, int64(95<<20), cfg.MaxUploadBytes)
	require.Equal(t, int64(5120<<20), cfg.MaxFileBytes, "LF-03: a file of up to 5 GB goes through chunks")
	require.Equal(t, int64(512<<20), cfg.WhatsAppMaxFileBytes, "a WhatsApp media of up to 512 MB")
	require.Equal(t, int64(48<<20), cfg.WhatsAppLinkFilesBytes, "LFL-01: WhatsApp files over 48 MB go as a link")
	require.Equal(t, int64(2048<<20), cfg.DiskReserveBytes, "LF-07: 2 GB stay free on the data disk")
	require.Equal(t, slog.LevelInfo, cfg.LogLevel)
	require.Equal(t, "json", cfg.LogFormat)
	require.Empty(t, cfg.TrustedProxies)
	require.False(t, cfg.SecureCookies())
	require.False(t, cfg.AllowPrivateNetworks, "CON-13: connectors reach only public addresses by default")
	require.Nil(t, cfg.PrivateNetworkAllowlist, "S6: no private destination is listed by default")
	require.Nil(t, cfg.MemoryLimit, "OPS-06: without PARTYLINE_MEMORY_LIMIT the container's limit applies")
	require.False(t, cfg.SkipMigrationBackup, "OPS-07: the pre-migration backup is on by default")
	require.Equal(t, 5, cfg.MigrationBackupsKeep, "OPS-07: the newest five backups are kept")
	require.Empty(t, cfg.TranscribeURL, "TR-06: server transcription is off without a service")
	require.Equal(t, "Systran/faster-whisper-small", cfg.TranscribeModel)
	require.Zero(t, cfg.AttachmentRetentionDays, "RET-01: attachments are kept forever by default")
}

func TestLoadOverrides(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"PARTYLINE_ADDR":                      "127.0.0.1:9000",
		"PARTYLINE_DATA_DIR":                  "/var/lib/partyline",
		"PARTYLINE_PUBLIC_URL":                "https://chat.example.com",
		"PARTYLINE_SECRET_KEY":                "c2VjcmV0",
		"PARTYLINE_MAX_UPLOAD_MB":             "10",
		"PARTYLINE_MAX_FILE_MB":               "20480",
		"PARTYLINE_WHATSAPP_MAX_FILE_MB":      "100",
		"PARTYLINE_WHATSAPP_LINK_FILES_MB":    "24",
		"PARTYLINE_DISK_RESERVE_MB":           "0",
		"PARTYLINE_LOG_LEVEL":                 "debug",
		"PARTYLINE_LOG_FORMAT":                "text",
		"PARTYLINE_TRUSTED_PROXIES":           "10.0.0.0/8, 192.168.1.1",
		"PARTYLINE_ALLOW_PRIVATE_NETWORKS":    "true",
		"PARTYLINE_PRIVATE_NETWORK_ALLOWLIST": "192.168.1.0/24, localhost:8088",
		"PARTYLINE_SKIP_MIGRATION_BACKUP":     "1",
		"PARTYLINE_MIGRATION_BACKUPS_KEEP":    "12",
		"PARTYLINE_TRANSCRIBE_URL":            "http://whisper:8000",
		"PARTYLINE_TRANSCRIBE_MODEL":          "Systran/faster-whisper-medium",
		"PARTYLINE_TRANSCRIBE_API_KEY":        " gsk_abc ",
		"PARTYLINE_ATTACHMENT_RETENTION_DAYS": "30",
	}))
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1:9000", cfg.Addr)
	require.Equal(t, "/var/lib/partyline", cfg.DataDir)
	require.Equal(t, "https://chat.example.com", cfg.PublicURL.String())
	require.Equal(t, "c2VjcmV0", cfg.SecretKey)
	require.Equal(t, int64(10<<20), cfg.MaxUploadBytes)
	require.Equal(t, int64(20480<<20), cfg.MaxFileBytes)
	require.Equal(t, int64(100<<20), cfg.WhatsAppMaxFileBytes)
	require.Equal(t, int64(24<<20), cfg.WhatsAppLinkFilesBytes)
	require.Zero(t, cfg.DiskReserveBytes, "LF-07: a reserve of 0 is a value")
	require.Equal(t, slog.LevelDebug, cfg.LogLevel)
	require.Equal(t, "text", cfg.LogFormat)
	require.Equal(t, []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("192.168.1.1/32"),
	}, cfg.TrustedProxies)
	require.True(t, cfg.AllowPrivateNetworks)
	want, err := safehttp.ParseAllowlist("192.168.1.0/24,localhost:8088")
	require.NoError(t, err)
	require.Equal(t, want, cfg.PrivateNetworkAllowlist)
	require.True(t, cfg.SkipMigrationBackup)
	require.Equal(t, 12, cfg.MigrationBackupsKeep)
	require.Equal(t, "http://whisper:8000", cfg.TranscribeURL)
	require.Equal(t, "Systran/faster-whisper-medium", cfg.TranscribeModel)
	require.Equal(t, "gsk_abc", cfg.TranscribeAPIKey, "TR-12: trimmed, as pasted keys often end in a newline")
	require.Equal(t, 30, cfg.AttachmentRetentionDays)
}

func TestLoadInvalidValuesNameTheVariable(t *testing.T) {
	cases := map[string]string{
		"PARTYLINE_PUBLIC_URL":                "not a url",
		"PARTYLINE_MAX_UPLOAD_MB":             "lots",
		"PARTYLINE_MAX_FILE_MB":               "0",
		"PARTYLINE_DISK_RESERVE_MB":           "-1",
		"PARTYLINE_TRUSTED_PROXIES":           "10.0.0.0/99",
		"PARTYLINE_LOG_LEVEL":                 "loud",
		"PARTYLINE_LOG_FORMAT":                "xml",
		"PARTYLINE_ALLOW_PRIVATE_NETWORKS":    "maybe",
		"PARTYLINE_PRIVATE_NETWORK_ALLOWLIST": "10.0.0.0/8,not a host",
		"PARTYLINE_MEMORY_LIMIT":              "512MB",
		"PARTYLINE_SKIP_MIGRATION_BACKUP":     "maybe",
		"PARTYLINE_MIGRATION_BACKUPS_KEEP":    "-1",
		"PARTYLINE_ATTACHMENT_RETENTION_DAYS": "-1",
		"PARTYLINE_TRANSCRIBE_URL":            "whisper:8000",
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Load(env(map[string]string{name: value}))
			require.Error(t, err)
			require.Contains(t, err.Error(), name)
		})
	}
}

// OPS-06: PARTYLINE_MEMORY_LIMIT is a size or off, and a wrong one fails the start with what is expected.
func TestLoadMemoryLimit(t *testing.T) {
	cfg, err := Load(env(map[string]string{"PARTYLINE_MEMORY_LIMIT": "300MiB"}))
	require.NoError(t, err)
	require.Equal(t, &memlimit.Limit{Bytes: 300 << 20}, cfg.MemoryLimit)

	cfg, err = Load(env(map[string]string{"PARTYLINE_MEMORY_LIMIT": "off"}))
	require.NoError(t, err)
	require.Equal(t, &memlimit.Limit{Off: true}, cfg.MemoryLimit)

	for _, value := range []string{"0", "1MiB", "-1", "auto"} {
		_, err := Load(env(map[string]string{"PARTYLINE_MEMORY_LIMIT": value}))
		require.ErrorContains(t, err, "PARTYLINE_MEMORY_LIMIT: invalid size", value)
	}
}

// OPS-07: 0 backups kept is a value (keep all), not an error.
func TestLoadKeepsEveryMigrationBackup(t *testing.T) {
	cfg, err := Load(env(map[string]string{"PARTYLINE_MIGRATION_BACKUPS_KEEP": "0"}))
	require.NoError(t, err)
	require.Zero(t, cfg.MigrationBackupsKeep)
}

func TestLoadRejectsBadPublicURLs(t *testing.T) {
	for _, value := range []string{"ftp://example.com", "example.com", "https://"} {
		_, err := Load(env(map[string]string{"PARTYLINE_PUBLIC_URL": value}))
		require.Error(t, err, value)
		require.Contains(t, err.Error(), "PARTYLINE_PUBLIC_URL")
	}
}

func TestLoadRejectsNonPositiveUpload(t *testing.T) {
	for _, value := range []string{"0", "-5"} {
		_, err := Load(env(map[string]string{"PARTYLINE_MAX_UPLOAD_MB": value}))
		require.Error(t, err, value)
		require.Contains(t, err.Error(), "PARTYLINE_MAX_UPLOAD_MB")
	}
}

// LF-03, LF-07: the sizes of an upload session are whole MiB that fit in bytes.
func TestLoadRejectsBadFileSizes(t *testing.T) {
	for name, values := range map[string][]string{
		"PARTYLINE_MAX_FILE_MB":            {"0", "-1", "5GB", "9223372036854775807"},
		"PARTYLINE_WHATSAPP_MAX_FILE_MB":   {"0", "-1", "512MB"},
		"PARTYLINE_WHATSAPP_LINK_FILES_MB": {"-1", "-5", "48MB", "9223372036854775807"},
		"PARTYLINE_DISK_RESERVE_MB":        {"-1", "lots", "9223372036854775807"},
	} {
		for _, value := range values {
			_, err := Load(env(map[string]string{name: value}))
			require.ErrorContains(t, err, name, value)
		}
	}
}

// LFL-01: PARTYLINE_WHATSAPP_LINK_FILES_MB is a size from 0 (links off, every file as base64) up.
func TestLoadWhatsAppLinkFiles(t *testing.T) {
	cfg, err := Load(env(map[string]string{"PARTYLINE_WHATSAPP_LINK_FILES_MB": "0"}))
	require.NoError(t, err)
	require.Zero(t, cfg.WhatsAppLinkFilesBytes, "0 turns links off")
	cfg, err = Load(env(map[string]string{"PARTYLINE_WHATSAPP_LINK_FILES_MB": "64"}))
	require.NoError(t, err)
	require.Equal(t, int64(64<<20), cfg.WhatsAppLinkFilesBytes)
}

func TestSecureCookiesFollowsPublicURLScheme(t *testing.T) {
	cfg, err := Load(env(map[string]string{"PARTYLINE_PUBLIC_URL": "https://chat.example.com"}))
	require.NoError(t, err)
	require.True(t, cfg.SecureCookies())

	cfg, err = Load(env(map[string]string{"PARTYLINE_PUBLIC_URL": "http://chat.example.com"}))
	require.NoError(t, err)
	require.False(t, cfg.SecureCookies())
}

// RET-01: the attachment retention is a whole number of days from 0 (keep forever) to 36500.
func TestLoadAttachmentRetention(t *testing.T) {
	cfg, err := Load(env(map[string]string{"PARTYLINE_ATTACHMENT_RETENTION_DAYS": "36500"}))
	require.NoError(t, err)
	require.Equal(t, settings.MaxAttachmentRetentionDays, cfg.AttachmentRetentionDays)
	for _, value := range []string{"-1", "36501", "30d", "1.5"} {
		_, err := Load(env(map[string]string{"PARTYLINE_ATTACHMENT_RETENTION_DAYS": value}))
		require.ErrorContains(t, err, "PARTYLINE_ATTACHMENT_RETENTION_DAYS", value)
	}
}

// LG-06: PARTYLINE_LOOP_GUARD is on by default, off turns the guard off, anything else is refused.
func TestLoopGuardSetting(t *testing.T) {
	cfg, err := Load(env(nil))
	require.NoError(t, err)
	require.False(t, cfg.LoopGuardOff)
	cfg, err = Load(env(map[string]string{"PARTYLINE_LOOP_GUARD": "OFF"}))
	require.NoError(t, err)
	require.True(t, cfg.LoopGuardOff)
	_, err = Load(env(map[string]string{"PARTYLINE_LOOP_GUARD": "maybe"}))
	require.ErrorContains(t, err, "PARTYLINE_LOOP_GUARD")
}
