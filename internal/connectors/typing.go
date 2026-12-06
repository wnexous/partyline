package connectors

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"
)

// Typing times (TP-01a).
const (
	// TypingPerChar is how long "typing" shows for each character of a text.
	TypingPerChar = 50 * time.Millisecond
	// MinTyping and MaxTyping bound the typing time of a text or a caption.
	MinTyping = time.Second
	MaxTyping = 6 * time.Second
	// RecordingTime is how long "recording" shows before an audio file.
	RecordingTime = 3 * time.Second
)

// TypingFor is how long a person would type text: 50 ms a character, at least 1 s and at most 6 s
// (TP-01a). An empty text (a file without a caption) types for the minimum.
func TypingFor(text string) time.Duration {
	d := time.Duration(utf8.RuneCountInString(text)) * TypingPerChar
	return min(max(d, MinTyping), MaxTyping)
}

// typingOf is the activity to show before a send of text and, when set, a file: "recording" for an audio
// file sent as audio, else typing for the text (the caption of a file) (TP-01a).
func typingOf(chatID, text string, file *SendFile) Typing {
	if file != nil && !file.AsDocument && strings.HasPrefix(file.Mime, "audio/") {
		return Typing{ChatID: chatID, Recording: true, Duration: RecordingTime}
	}
	return Typing{ChatID: chatID, Duration: TypingFor(text)}
}

// KeepShowing shows an activity for d with a platform whose indicator lasts a few seconds or until a message
// arrives (Telegram, Discord): show, wait every (or what is left of d), show again, until d has passed; then
// the message follows, which ends the indicator (TP-01c). wait sleeps, or returns early with ctx's error;
// nil sleeps for real. The first failure of show is returned.
func KeepShowing(ctx context.Context, d, every time.Duration, wait func(context.Context, time.Duration) error, show func() error) error {
	if wait == nil {
		wait = sleep
	}
	for left := d; ; {
		if err := show(); err != nil {
			return err
		}
		step := min(every, left)
		if err := wait(ctx, step); err != nil {
			return err
		}
		if left -= step; left <= 0 {
			return nil
		}
	}
}
