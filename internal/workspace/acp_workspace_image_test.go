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

// imageAttachment builds a PNG attachment the way the composer does.
func imageAttachment(t *testing.T, path string) message.Attachment {
	t.Helper()
	return message.Attachment{
		FilePath: path,
		FileName: "red.png",
		MimeType: "image/png",
		Content:  mustDecodePNG(t),
	}
}

// mustDecodePNG decodes the embedded fixture.
func mustDecodePNG(t *testing.T) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(testImagePNG)
	require.NoError(t, err)
	return data
}

// TestBuildPromptPayloadImages verifies image attachments become base64
// image blocks plus local BinaryContent parts when the agent supports images.
func TestBuildPromptPayloadImages(t *testing.T) {
	t.Parallel()

	att := imageAttachment(t, "/tmp/red.png")
	payload := buildPromptPayload("look at this", []message.Attachment{att}, Strategy{Kind: StrategyPromptImages})

	require.Empty(t, payload.ImageFallbacks)
	require.Equal(t, "look at this", payload.Text, "supported images must not degrade to @paths")
	require.Len(t, payload.Blocks, 2)
	require.NotNil(t, payload.Blocks[0].Text)
	require.Equal(t, "look at this", payload.Blocks[0].Text.Text)
	require.NotNil(t, payload.Blocks[1].Image)
	require.Equal(t, "image/png", payload.Blocks[1].Image.MimeType)
	decoded, err := base64.StdEncoding.DecodeString(payload.Blocks[1].Image.Data)
	require.NoError(t, err)
	require.Equal(t, att.Content, decoded)

	// The locally echoed user message carries the same image so the
	// composer echo can show it.
	require.Len(t, payload.Parts, 2)
	text, ok := payload.Parts[0].(message.TextContent)
	require.True(t, ok)
	require.Equal(t, "look at this", text.Text)
	image, ok := payload.Parts[1].(message.BinaryContent)
	require.True(t, ok)
	require.Equal(t, "image/png", image.MIMEType)
	require.Equal(t, "red.png", image.Path)
	require.Equal(t, att.Content, image.Data)
}

// TestBuildPromptPayloadImagesUnsupported verifies the @path fallback when
// the agent did not advertise image prompts.
func TestBuildPromptPayloadImagesUnsupported(t *testing.T) {
	t.Parallel()

	att := imageAttachment(t, "/tmp/red.png")
	payload := buildPromptPayload("look at this", []message.Attachment{att}, Strategy{Kind: StrategyPromptImagePaths})

	require.Equal(t, 1, payload.ImageFallbacks)
	require.Contains(t, payload.Text, "@"+att.FilePath)
	require.Len(t, payload.Blocks, 1)
	require.Nil(t, payload.Blocks[0].Image)
	require.Len(t, payload.Parts, 1, "no image part reaches the local echo on the fallback path")
}

// TestBuildPromptPayloadImageWithoutContent verifies an image attachment
// with no bytes still degrades to the path fallback rather than sending an
// empty image block.
func TestBuildPromptPayloadImageWithoutContent(t *testing.T) {
	t.Parallel()

	att := message.Attachment{FilePath: "/tmp/red.png", FileName: "red.png", MimeType: "image/png"}
	payload := buildPromptPayload("x", []message.Attachment{att}, Strategy{Kind: StrategyPromptImages})

	require.Equal(t, 1, payload.ImageFallbacks)
	require.Len(t, payload.Blocks, 1)
	require.Contains(t, payload.Text, "@"+att.FilePath)
}

// TestBuildPromptPayloadHugeUnknownMime verifies a large payload with an
// unfamiliar MIME type is not mistaken for an image and does not panic.
func TestBuildPromptPayloadHugeUnknownMime(t *testing.T) {
	t.Parallel()

	data := bytes.Repeat([]byte{0xab}, 1<<20)
	att := message.Attachment{
		FilePath: "/tmp/weird.bin",
		FileName: "weird.bin",
		MimeType: "application/x-unknown",
		Content:  data,
	}
	payload := buildPromptPayload("huge", []message.Attachment{att}, Strategy{Kind: StrategyPromptImages})

	require.Len(t, payload.Blocks, 1)
	require.Contains(t, payload.Text, "@"+att.FilePath)
}

// TestBuildPromptPayloadHugeImage verifies a one-megabyte image payload is
// encoded without truncation.
func TestBuildPromptPayloadHugeImage(t *testing.T) {
	t.Parallel()

	data := bytes.Repeat([]byte{0xab}, 1<<20)
	att := message.Attachment{
		FilePath: "/tmp/weird.png",
		FileName: "weird.png",
		MimeType: "image/png",
		Content:  data,
	}
	payload := buildPromptPayload("huge", []message.Attachment{att}, Strategy{Kind: StrategyPromptImages})

	require.Len(t, payload.Blocks, 2)
	require.NotNil(t, payload.Blocks[1].Image)
	require.Equal(t, "image/png", payload.Blocks[1].Image.MimeType)
	decoded, err := base64.StdEncoding.DecodeString(payload.Blocks[1].Image.Data)
	require.NoError(t, err)
	require.Equal(t, data, decoded)
}

// TestACPWorkspaceOutboundImageSendsBlock drives the mock agent with an
// image attachment and checks it received exactly one image block.
func TestACPWorkspaceOutboundImageSendsBlock(t *testing.T) {
	agent := os.Getenv("ACP_ECHO_AGENT")
	if agent == "" {
		t.Skip("set ACP_ECHO_AGENT to an ACP agent binary to run this test")
	}
	t.Setenv("ACP_MOCK_META", "1")

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	w, err := NewACPWorkspace(ctx, agent, nil, nil)
	require.NoError(t, err)
	defer w.Shutdown()
	require.True(t, w.Capabilities().PromptImages, "mock agent advertises image prompts")

	sess, err := w.CreateSession(ctx, "outbound image")
	require.NoError(t, err)
	log := collectTexts(ctx, w)

	att := imageAttachment(t, "/tmp/red.png")
	require.NoError(t, w.AgentRun(ctx, sess.ID, "what colour is this?", att))

	log.waitFor(t, "[images=1]", 90*time.Second)

	// The local echo carries the image so the composer shows it.
	msgs, err := w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	found := false
	for _, msg := range msgs {
		if msg.Role != message.User {
			continue
		}
		for _, image := range msg.BinaryContent() {
			require.Equal(t, "image/png", image.MIMEType)
			require.Equal(t, att.Content, image.Data)
			found = true
		}
	}
	require.True(t, found, "the local user message must carry the image part")
}

// TestACPWorkspaceOutboundImageCapabilityOff verifies an agent without image
// prompt support gets the @path fallback and no image block.
func TestACPWorkspaceOutboundImageCapabilityOff(t *testing.T) {
	agent := os.Getenv("ACP_ECHO_AGENT")
	if agent == "" {
		t.Skip("set ACP_ECHO_AGENT to an ACP agent binary to run this test")
	}
	t.Setenv("ACP_MOCK_META", "1")
	t.Setenv("ACP_MOCK_NO_IMAGE_CAP", "1")

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	w, err := NewACPWorkspace(ctx, agent, nil, nil)
	require.NoError(t, err)
	defer w.Shutdown()
	require.False(t, w.Capabilities().PromptImages)

	sess, err := w.CreateSession(ctx, "no image prompts")
	require.NoError(t, err)
	log := collectTexts(ctx, w)

	att := imageAttachment(t, "/tmp/red.png")
	require.NoError(t, w.AgentRun(ctx, sess.ID, "what colour is this?", att))

	log.waitFor(t, "[images=0]", 90*time.Second)

	msgs, err := w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	for _, msg := range msgs {
		if msg.Role != message.User {
			continue
		}
		require.Empty(t, msg.BinaryContent())
		require.Contains(t, msg.Content().Text, "@"+att.FilePath)
	}
}
