package model

import (
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestQueueItemKeepsMultilinePromptOnOneRow(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	got := ansi.Strip(queueList([]string{"first\nsecond", "third"}, u.com.Styles))
	require.Equal(t, 2, strings.Count(got, "\n")+1)
	require.Contains(t, got, "first second")
}

func TestExpandedPillsLeaveRoomForVisibleImageStrip(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.attachments = attachments.New(attachments.NewRenderer(u.com.Styles.Attachments))
	u.attachments.SetImageSupport(&fimage.ImageSupport{
		Graphics: true,
		Encoding: fimage.EncodingBlocks,
		CellSize: fimage.CellSize{Width: 8, Height: 16},
	})
	u.session = &session.Session{ID: "s1"}
	u.promptQueue.SetFetched([]string{"queued"})
	u.pillsExpanded = true
	u.focusedPillSection = pillSectionQueue

	u.updateLayoutAndSize()
	without := u.layout.pills.Dy()
	// Non-image attachments are inline tokens only and do not reserve a strip
	// row or move the pills panel.
	_ = u.stageComposerAttachment(message.Attachment{
		FileName: "paste_1.txt", FilePath: "paste_1.txt", MimeType: "text/plain", Content: []byte("x"),
	})
	require.Len(t, u.attachments.List(), 1)
	require.Equal(t, without, u.layout.pills.Dy(), "inline tokens must not add a tray row")
	require.Equal(t, u.pillsAreaHeight(), strings.Count(u.pillsView, "\n")+1)

	// A visible image strip sits flush below the pills panel, so the open
	// list reserves one blank row above it.
	image := message.Attachment{
		FilePath: "/tmp/a.png", FileName: "a.png", MimeType: "image/png",
		Content: testPreviewPNGBytes(t),
	}
	_ = u.stageComposerAttachment(image)
	require.Len(t, u.attachments.List(), 2)
	require.Equal(t, without+1, u.layout.pills.Dy(), "adding a visible image strip relays out")
	require.Equal(t, u.pillsAreaHeight(), strings.Count(u.pillsView, "\n")+1)

	u.pillsExpanded = false
	require.Equal(t, pillHeightWithBorder, u.pillsAreaHeight(), "a closed list needs no gap")
}
