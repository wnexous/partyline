package whatsapp

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/connectors"
)

// outFileServer serves the one-time links of a registry the way the API does, so the fake
// evolution-go downloads the file from a real URL.
func outFileServer(t *testing.T) *connectors.OutFileLinks {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	base := &url.URL{Scheme: "http", Host: srv.Listener.Addr().String()}
	links := connectors.NewOutFileLinks(base, true, nil, nil)
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, err := links.Open(strings.TrimPrefix(r.URL.Path, connectors.OutFileLinkPath))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		rc, err := f.Open()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() { _ = rc.Close() }()
		w.Header().Set("Content-Type", f.Mime)
		w.Header().Set("Content-Length", strconv.FormatInt(f.Size, 10))
		_, _ = io.Copy(w, rc)
	})
	srv.Start()
	t.Cleanup(srv.Close)
	return links
}

// linkConnector builds a connector that offers one-time links above linkAbove bytes.
func linkConnector(t *testing.T, f *fakeEvolution, links *connectors.OutFileLinks, linkAbove int64) *Connector {
	t.Helper()
	cfg := connectors.Config{"base_url": f.srv.URL, "api_key": globalKey, "instances": []string{testInstance}}
	norm, errs := KindWithLimits(DefaultMaxFile, linkAbove).Validate(cfg)
	require.Empty(t, errs)
	c, err := build(norm, connectors.Deps{
		AllowPrivateNetworks: true, ID: "c1", UserAgent: userAgent, OutFileLink: links.URL,
	}, DefaultMaxFile, linkAbove)
	require.NoError(t, err)
	return c
}

// mediaFile is an outbound file of exactly len(content) bytes.
func mediaFile(name, mime, content string) connectors.OutFile {
	return connectors.OutFile{Name: name, Mime: mime, Size: int64(len(content)), Open: func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(content)), nil
	}}
}

// LFL-01, LFL-02: a file over PARTYLINE_WHATSAPP_LINK_FILES_MB goes to /send/media as a one-time link
// under the server's public URL instead of base64; the platform downloads the exact bytes through it
// and the link dies as soon as the send returns.
func TestSendMediaOverTheLinkLimitGoesByLink(t *testing.T) {
	f := newFakeEvolution(t)
	f.mu.Lock()
	f.fetchLinks = true
	f.mu.Unlock()
	links := outFileServer(t)
	c := linkConnector(t, f, links, 8)
	content := strings.Repeat("large-file-", 100)

	_, err := c.Send(context.Background(), connectors.Outbound{ChatID: ChatID(testInstance, groupJID), Files: []connectors.OutFile{
		mediaFile("big.pdf", "application/pdf", content),
	}})
	require.NoError(t, err)
	req := f.next("/send/media")
	link, ok := req.Body["url"].(string)
	require.True(t, ok, "url is a link, not base64")
	require.True(t, strings.HasPrefix(link, "http://"), link)
	require.NotEqual(t, base64.StdEncoding.EncodeToString([]byte(content)), req.Body["url"])
	require.Equal(t, groupJID, req.Body["number"], "every other field stays as today")
	require.Equal(t, "document", req.Body["type"])
	require.Equal(t, "big.pdf", req.Body["filename"])
	require.Equal(t, "", req.Body["caption"])

	f.mu.Lock()
	require.NoError(t, f.fetchErr)
	require.Equal(t, content, string(f.fetched), "evolution-go downloaded the exact bytes")
	f.mu.Unlock()

	resp, err := http.Get(link) // #nosec G107 -- the test's own link
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusNotFound, resp.StatusCode, "the link died with the send")
}

// LFL-01: a file at or under the limit still goes as base64, as today.
func TestSendMediaAtTheLinkLimitStaysBase64(t *testing.T) {
	f := newFakeEvolution(t)
	links := outFileServer(t)
	c := linkConnector(t, f, links, 8)
	content := "eightbyt"

	_, err := c.Send(context.Background(), connectors.Outbound{ChatID: ChatID(testInstance, groupJID), Files: []connectors.OutFile{
		mediaFile("small.pdf", "application/pdf", content),
	}})
	require.NoError(t, err)
	req := f.next("/send/media")
	require.Equal(t, base64.StdEncoding.EncodeToString([]byte(content)), req.Body["url"])
}

// LFL-01: 0 turns links off, so every file goes as base64 whatever its size.
func TestSendMediaWithLinksOffAlwaysUsesBase64(t *testing.T) {
	f := newFakeEvolution(t)
	links := outFileServer(t)
	c := linkConnector(t, f, links, 0)
	content := strings.Repeat("large-file-", 100)

	_, err := c.Send(context.Background(), connectors.Outbound{ChatID: ChatID(testInstance, groupJID), Files: []connectors.OutFile{
		mediaFile("big.pdf", "application/pdf", content),
	}})
	require.NoError(t, err)
	req := f.next("/send/media")
	require.Equal(t, base64.StdEncoding.EncodeToString([]byte(content)), req.Body["url"], "no link was made")
}

// LFL-01: without a link to offer (this server cannot be reached by the platform) a large file goes
// as base64, as before.
func TestSendMediaWithoutLinkServiceUsesBase64(t *testing.T) {
	f := newFakeEvolution(t)
	unreachable, err := url.Parse("http://partyline.example.test")
	require.NoError(t, err)
	links := connectors.NewOutFileLinks(unreachable, false, nil, nil) // http, and no private rules allow it
	c := linkConnector(t, f, links, 8)
	content := strings.Repeat("large-file-", 100)

	_, err = c.Send(context.Background(), connectors.Outbound{ChatID: ChatID(testInstance, groupJID), Files: []connectors.OutFile{
		mediaFile("big.pdf", "application/pdf", content),
	}})
	require.NoError(t, err)
	req := f.next("/send/media")
	require.Equal(t, base64.StdEncoding.EncodeToString([]byte(content)), req.Body["url"])
}

// LFL-04, PR-01: evolution-go failing to download the link fails the send with a reason that says the
// platform could not fetch the file from Partyline, so nothing went out and the AI may try again.
func TestSendMediaLinkFetchFailureIsRefused(t *testing.T) {
	f := newFakeEvolution(t)
	f.mu.Lock()
	f.sendErr = http.StatusBadGateway
	f.mu.Unlock()
	links := outFileServer(t)
	c := linkConnector(t, f, links, 8)

	_, err := c.Send(context.Background(), connectors.Outbound{ChatID: ChatID(testInstance, groupJID), Files: []connectors.OutFile{
		mediaFile("big.pdf", "application/pdf", strings.Repeat("large-file-", 100)),
	}})
	require.ErrorContains(t, err, "the platform could not fetch the file from Partyline")
	require.ErrorContains(t, err, "status 502")
	require.NotErrorIs(t, err, ErrUnauthorized)
}

// LFL-05: a send by link uses the uploads client of a base64 send, which adds no total timeout of its
// own: the send's own attempt deadline (a file's 90 s plus 1 s per MB) is what bounds evolution-go
// downloading then uploading the file.
func TestLinkSendKeepsTheUploadsClientTimeout(t *testing.T) {
	f := newFakeEvolution(t)
	links := outFileServer(t)
	c := linkConnector(t, f, links, 8)
	require.Zero(t, c.uploads.Timeout, "no shorter client timeout than a base64 send")
	require.GreaterOrEqual(t, int64(connectors.FileAttemptTimeout(connectors.SendFileTimeout, 48<<20)), int64(connectors.SendFileTimeout)+48)
}
