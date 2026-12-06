package discord

import (
	"context"
	"fmt"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/wnexous/partyline/internal/connectors"
)

var _ connectors.Typist = (*Connector)(nil)

// typingRefresh is how often typing is triggered again: Discord shows it for 10 s or until the bot posts.
const typingRefresh = 8 * time.Second

// Typing shows that the bot is typing in the channel, again every 8 s, for the duration (TP-01c). Discord has
// no "recording": an audio file types too.
func (c *Connector) Typing(ctx context.Context, t connectors.Typing) error {
	return connectors.KeepShowing(ctx, t.Duration, typingRefresh, c.wait, func() error {
		if err := c.s.ChannelTyping(t.ChatID, discordgo.WithContext(ctx)); err != nil {
			return fmt.Errorf("typing: %w", err)
		}
		return nil
	})
}
