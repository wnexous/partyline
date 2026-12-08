package connectors_test

import (
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/connectors"
	"github.com/wnexous/partyline/internal/connectors/safehttp"
)

// file registers content as an outbound file of size len(content).
func outFile(content string) connectors.OutFile {
	return connectors.OutFile{Name: "plan.txt", Mime: "text/plain", Size: int64(len(content)), Open: func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(content)), nil
	}}
}

// LFL-02: a one-time link is unguessable, is served from the public URL, opens the file through its
// own Open and stops working after two downloads.
func TestOutFileLinksServeAFileOnce(t *testing.T) {
	base, err := url.Parse("https://partyline.example.test/")
	require.NoError(t, err)
	links := connectors.NewOutFileLinks(base, false, nil, nil)
	link, _ := links.URL(outFile("synthetic plan"))
	require.True(t, strings.HasPrefix(link, "https://partyline.example.test"+connectors.OutFileLinkPath), link)
	token := strings.TrimPrefix(link, "https://partyline.example.test"+connectors.OutFileLinkPath)
	require.Len(t, token, 43, "256 bits from crypto/rand, URL-safe")

	for i := 0; i < connectors.OutFileLinkDownloads; i++ {
		f, err := links.Open(token)
		require.NoError(t, err)
		require.Equal(t, "plan.txt", f.Name)
		require.Equal(t, int64(len("synthetic plan")), f.Size)
		r, err := f.Open()
		require.NoError(t, err)
		data, err := io.ReadAll(r)
		require.NoError(t, err)
		require.Equal(t, "synthetic plan", string(data))
		require.NoError(t, r.Close())
	}
	_, err = links.Open(token)
	require.ErrorIs(t, err, connectors.ErrOutFileLink, "a third download is refused")

	_, err = links.Open("unknown-token")
	require.ErrorIs(t, err, connectors.ErrOutFileLink)

	link, release := links.URL(outFile("the report"))
	token = strings.TrimPrefix(link, "https://partyline.example.test"+connectors.OutFileLinkPath)
	release()
	_, err = links.Open(token)
	require.ErrorIs(t, err, connectors.ErrOutFileLink, "the link dies with its send")
}

// LFL-02: a link lives 30 minutes after it was made, whatever its downloads.
func TestOutFileLinksExpire(t *testing.T) {
	now := time.Unix(1792497600, 0)
	base, err := url.Parse("https://partyline.example.test")
	require.NoError(t, err)
	links := connectors.NewOutFileLinks(base, false, nil, func() time.Time { return now })
	link, _ := links.URL(outFile("the report"))
	token := strings.TrimPrefix(link, "https://partyline.example.test"+connectors.OutFileLinkPath)

	now = now.Add(connectors.OutFileLinkTTL)
	_, err = links.Open(token)
	require.ErrorIs(t, err, connectors.ErrOutFileLink, "expired")
}

// LFL-01: a link is offered only where the platform can fetch it: an https public URL, or a URL the
// private-network rules let a connector reach.
func TestOutFileLinksAreOnlyOfferedWhereAPlatformCanFetchThem(t *testing.T) {
	allow, err := safehttp.ParseAllowlist("localhost:8088")
	require.NoError(t, err)
	for _, tc := range []struct {
		publicURL    string
		allowPrivate bool
		allow        *safehttp.Allowlist
		want         bool
	}{
		{"https://partyline.example.test", false, nil, true},
		{"http://partyline.example.test", false, nil, false},
		{"http://partyline.example.test", true, nil, true},
		{"http://localhost:8088", false, allow, true},
		{"http://localhost:8089", false, allow, false},
	} {
		u, err := url.Parse(tc.publicURL)
		require.NoError(t, err)
		links := connectors.NewOutFileLinks(u, tc.allowPrivate, tc.allow, nil)
		link, release := links.URL(outFile("the report"))
		require.Equal(t, tc.want, link != "", tc.publicURL)
		release()
	}
}

// A file that has no content to open cannot be linked: the caller sends it as before.
func TestOutFileLinksRefuseAFileWithoutContent(t *testing.T) {
	base, err := url.Parse("https://partyline.example.test")
	require.NoError(t, err)
	links := connectors.NewOutFileLinks(base, false, nil, nil)
	link, release := links.URL(connectors.OutFile{Name: "gone.txt", Size: 3})
	require.Empty(t, link)
	release()
}
