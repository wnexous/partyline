package connectors

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/wnexous/partyline/internal/connectors/safehttp"
)

// One-time links for outbound files (LFL-02): a platform that fetches files by URL (evolution-go)
// downloads the file from Partyline, so the file itself never crosses a proxy's body limit.
const (
	// OutFileLinkPath is the path prefix of the one-time links a send offers the platform.
	OutFileLinkPath = "/api/v1/hooks/outfiles/"
	// OutFileLinkTTL is how long a one-time link lives: 30 minutes after it was made, or until its
	// send returns, whichever comes first.
	OutFileLinkTTL = 30 * time.Minute
	// OutFileLinkDownloads is how many times a token is served: evolution-go may retry one download.
	OutFileLinkDownloads = 2
)

// ErrOutFileLink is an unknown, expired or already served one-time link.
var ErrOutFileLink = errors.New("unknown or expired link")

// OutFileLinks issues the one-time, in-memory links a platform fetches an outbound file from. The
// file is not stored: the link opens it through its own OutFile.Open. Nothing outlives the send the
// link was made for (LFL-02).
type OutFileLinks struct {
	base      string
	reachable bool
	now       func() time.Time

	mu    sync.Mutex
	links map[string]*outFileLink
}

// outFileLink is one registered file.
type outFileLink struct {
	file      OutFile
	expires   time.Time
	downloads int
}

// NewOutFileLinks returns the registry of one-time links under publicURL. Links are offered only where
// the platform can fetch them (LFL-01): a public URL over https, or one the server's private-network
// rules let a connector reach (PARTYLINE_ALLOW_PRIVATE_NETWORKS, the private network allowlist, CON-13).
// now defaults to time.Now.
func NewOutFileLinks(publicURL *url.URL, allowPrivate bool, allow *safehttp.Allowlist, now func() time.Time) *OutFileLinks {
	if now == nil {
		now = time.Now
	}
	l := &OutFileLinks{now: now, links: map[string]*outFileLink{}}
	if publicURL == nil || publicURL.Host == "" {
		return l
	}
	l.base = strings.TrimRight(publicURL.String(), "/")
	l.reachable = fetchable(publicURL, allowPrivate, allow)
	return l
}

// fetchable reports whether a platform can download a link under u: an https public URL, or a URL the
// private-network rules let a connector reach.
func fetchable(u *url.URL, allowPrivate bool, allow *safehttp.Allowlist) bool {
	if u.Scheme == "https" {
		return true
	}
	if allowPrivate {
		return true
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	return allow.Allows(u.Hostname(), port)
}

// URL registers f for one send and returns its one-time link plus the function that takes the link
// down. Both are empty when f cannot be linked (the platform cannot reach this server), which tells
// the caller to send the file the usual way.
func (l *OutFileLinks) URL(f OutFile) (string, func()) {
	if l == nil || !l.reachable || f.Open == nil {
		return "", func() {}
	}
	token, err := newOutFileToken()
	if err != nil {
		return "", func() {}
	}
	now := l.now()
	l.mu.Lock()
	l.prune(now)
	l.links[token] = &outFileLink{file: f, expires: now.Add(OutFileLinkTTL)}
	l.mu.Unlock()
	return l.base + OutFileLinkPath + token, func() {
		l.mu.Lock()
		delete(l.links, token)
		l.mu.Unlock()
	}
}

// Open returns the file token points at and counts one download. An unknown token, an expired one and
// one whose downloads are used up (OutFileLinkDownloads) are ErrOutFileLink (LFL-02).
func (l *OutFileLinks) Open(token string) (OutFile, error) {
	if l == nil {
		return OutFile{}, ErrOutFileLink
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	link, ok := l.links[token]
	if !ok {
		return OutFile{}, ErrOutFileLink
	}
	if !now.Before(link.expires) || link.downloads >= OutFileLinkDownloads {
		delete(l.links, token)
		return OutFile{}, ErrOutFileLink
	}
	link.downloads++
	return link.file, nil
}

// prune drops the links whose 30 minutes are over.
func (l *OutFileLinks) prune(now time.Time) {
	for token, link := range l.links {
		if !now.Before(link.expires) {
			delete(l.links, token)
		}
	}
}

// newOutFileToken returns an unguessable URL-safe token: 256 bits from crypto/rand (LFL-02 wants at
// least 128).
func newOutFileToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}
