package workspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
)

// testImagePNG is an 8x8 opaque red PNG, base64-encoded, matching the image
// the mock agent emits for prompts containing "image:".
const testImagePNG = "iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAEUlEQVR42mP4z8CAFTEMLQkAKP8/wc53yE8AAAAASUVORK5CYII="

// newImageTestWorkspace returns a minimal workspace holding one assistant
// message, enough for applyUpdate to fold streamed content into.
func newImageTestWorkspace() *ACPWorkspace {
	return &ACPWorkspace{
		messages: map[string][]message.Message{
			"sess": {{
				ID:        "assistant",
				Role:      message.Assistant,
				SessionID: "sess",
			}},
		},
		events: make(chan tea.Msg, 16),
	}
}

// TestACPWorkspaceInboundImageChunk verifies an ACP image content block
// becomes a BinaryContent part on the streaming assistant message, and that
// text chunks keep working alongside it.
func TestACPWorkspaceInboundImageChunk(t *testing.T) {
	t.Parallel()

	w := newImageTestWorkspace()
	w.applyUpdate("sess", acpsdk.SessionUpdate{
		AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{
			Content: acpsdk.ImageBlock(testImagePNG, "image/png"),
		},
	}, false)

	msgs := w.messages["sess"]
	require.Len(t, msgs, 1)
	binaries := msgs[0].BinaryContent()
	require.Len(t, binaries, 1, "the image block must become a BinaryContent part")
	require.Equal(t, "image/png", binaries[0].MIMEType)
	require.Empty(t, binaries[0].Path, "ACP images arrive without a local path")

	want, err := base64.StdEncoding.DecodeString(testImagePNG)
	require.NoError(t, err)
	require.Equal(t, want, binaries[0].Data)

	// A following text chunk appends to the same message, not a new one.
	w.applyUpdate("sess", acpsdk.SessionUpdate{
		AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{
			Content: acpsdk.TextBlock("Here is the image."),
		},
	}, false)
	require.Len(t, w.messages["sess"], 1)
	require.Equal(t, "Here is the image.", w.messages["sess"][0].Content().Text)
	require.Len(t, w.messages["sess"][0].BinaryContent(), 1)
}

// TestACPWorkspaceInboundImageUndecodableDropped verifies a malformed image
// payload is dropped without panicking or corrupting the message.
func TestACPWorkspaceInboundImageUndecodableDropped(t *testing.T) {
	t.Parallel()

	w := newImageTestWorkspace()
	w.applyUpdate("sess", acpsdk.SessionUpdate{
		AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{
			Content: acpsdk.ImageBlock("not base64 at all!!", "image/png"),
		},
	}, false)

	require.Empty(t, w.messages["sess"][0].BinaryContent())
	require.Empty(t, w.messages["sess"][0].Content().Text)
}

// TestACPWorkspaceInboundImageFromAgent runs the mock agent and checks the
// image block it streams becomes a BinaryContent part the TUI can render.
// Skipped unless ACP_ECHO_AGENT points at an ACP agent binary.
func TestACPWorkspaceInboundImageFromAgent(t *testing.T) {
	agent := os.Getenv("ACP_ECHO_AGENT")
	if agent == "" {
		t.Skip("set ACP_ECHO_AGENT to an ACP agent binary to run this test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	w, err := NewACPWorkspace(ctx, agent, nil, nil)
	require.NoError(t, err)
	defer w.Shutdown()

	sess, err := w.CreateSession(ctx, "image")
	require.NoError(t, err)
	require.NoError(t, w.AgentRun(ctx, sess.ID, "image: describe the red square"))

	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		msgs, err := w.ListMessages(ctx, sess.ID)
		require.NoError(t, err)
		for _, msg := range msgs {
			for _, image := range msg.BinaryContent() {
				require.Equal(t, "image/png", image.MIMEType)
				require.True(t, bytes.HasPrefix(image.Data, []byte("\x89PNG\r\n\x1a\n")),
					"decoded payload must be the PNG the agent sent")
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no BinaryContent part arrived from the agent image chunk")
}
