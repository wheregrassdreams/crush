package chat

import (
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// newTimestampedUserItem builds a UserMessageItem carrying text and a creation
// timestamp, with a real attachments renderer.
func newTimestampedUserItem(text string, createdAt int64) *UserMessageItem {
	sty := styles.CharmtonePantera()
	msg := &message.Message{
		ID:        "test-id",
		Role:      message.User,
		CreatedAt: createdAt,
		Parts:     []message.ContentPart{message.TextContent{Text: text}},
	}
	r := attachments.NewRenderer(sty.Attachments)
	return NewUserMessageItem(&sty, msg, r).(*UserMessageItem)
}

// TestRawRender_NormalMessage verifies that a plain user message renders its
// text as markdown.
func TestRawRender_NormalMessage(t *testing.T) {
	t.Parallel()

	item := newTimestampedUserItem("This is a normal user message.", time.Now().Unix())
	out := ansi.Strip(item.RawRender(80))

	require.Contains(t, out, "This is a normal user message.")
}
