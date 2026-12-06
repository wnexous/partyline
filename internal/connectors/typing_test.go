package connectors

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TP-01a: 50 ms a character, at least 1 s and at most 6 s; characters, not bytes.
func TestTypingFor(t *testing.T) {
	for _, tc := range []struct {
		text string
		want time.Duration
	}{
		{"", time.Second},
		{"ok", time.Second},
		{strings.Repeat("a", 20), time.Second},
		{strings.Repeat("a", 21), 1050 * time.Millisecond},
		{strings.Repeat("a", 60), 3 * time.Second},
		{strings.Repeat("ã", 60), 3 * time.Second},
		{strings.Repeat("a", 120), 6 * time.Second},
		{strings.Repeat("a", 5000), 6 * time.Second},
	} {
		require.Equal(t, tc.want, TypingFor(tc.text), "%d characters", len([]rune(tc.text)))
	}
}

// TP-01a: an audio file sent as audio records for 3 s; an audio sent as a document, or any other file,
// types for its caption (at least 1 s); a text types for itself.
func TestTypingOfFiles(t *testing.T) {
	audio := &SendFile{Name: "v.ogg", Mime: "audio/ogg", Size: 1}
	require.Equal(t, Typing{ChatID: "c", Recording: true, Duration: RecordingTime}, typingOf("c", "a caption of some length here", audio))
	doc := &SendFile{Name: "v.ogg", Mime: "audio/ogg", Size: 1, AsDocument: true}
	require.Equal(t, Typing{ChatID: "c", Duration: time.Second}, typingOf("c", "", doc))
	photo := &SendFile{Name: "p.png", Mime: "image/png", Size: 1}
	require.Equal(t, Typing{ChatID: "c", Duration: 3 * time.Second}, typingOf("c", strings.Repeat("x", 60), photo))
	require.Equal(t, Typing{ChatID: "c", Duration: time.Second}, typingOf("c", "", photo))
	require.Equal(t, Typing{ChatID: "c", Duration: 6 * time.Second}, typingOf("c", strings.Repeat("x", 400), nil))
}

// TP-02a: the sends of a chat take their turns in the order they joined, one at a time; another chat's
// lane is free meanwhile.
func TestLanesKeepTheOrderOfAChat(t *testing.T) {
	var l lanes
	first := l.join("a")
	second := l.join("a")
	third := l.join("a")
	other := l.join("b")
	require.Equal(t, 3, l.queued("a"))
	other.wait() // never waits for chat a
	other.release()
	require.Zero(t, l.queued("b"))

	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup
	for name, tn := range map[string]*turn{"third": third, "second": second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tn.wait()
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			tn.release()
		}()
	}
	first.wait()
	order = append(order, "first")
	first.release()
	first.release() // a second release changes nothing
	wg.Wait()
	require.Equal(t, []string{"first", "second", "third"}, order)
	require.Zero(t, l.queued("a"), "the lane goes once nobody holds it")
}

// TP-01c: an indicator that lasts a few seconds is shown again every interval until the time has passed.
func TestKeepShowing(t *testing.T) {
	var shows int
	var waited []time.Duration
	wait := func(_ context.Context, d time.Duration) error { waited = append(waited, d); return nil }
	show := func() error { shows++; return nil }
	require.NoError(t, KeepShowing(context.Background(), 10*time.Second, 4*time.Second, wait, show))
	require.Equal(t, 3, shows)
	require.Equal(t, []time.Duration{4 * time.Second, 4 * time.Second, 2 * time.Second}, waited)

	shows, waited = 0, nil
	require.NoError(t, KeepShowing(context.Background(), time.Second, 4*time.Second, wait, show))
	require.Equal(t, []any{1, []time.Duration{time.Second}}, []any{shows, waited})

	refused := errors.New("refused")
	require.ErrorIs(t, KeepShowing(context.Background(), time.Second, time.Second, wait, func() error { return refused }), refused)
}
