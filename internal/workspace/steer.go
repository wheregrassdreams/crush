package workspace

import (
	"context"
	"errors"
	"fmt"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/message"
)

// AgentSteer injects a prompt into an in-flight turn. When the sideband
// queue feature is ready it routes through queue.submit mode "steer" so the
// item appears in the native queue; otherwise it uses the negotiated "steer"
// extension. It resolves the capability through the set first: when steer
// was not negotiated (declared but not echoed, or never observed) it reports
// why with provenance instead of emulating steering with the client queue.
// It does not create a new user message or a new assistant turn; the agent
// is responsible for folding the steer into the running turn.
func (w *ACPWorkspace) AgentSteer(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) error {
	if w.SidebandQueueAvailable() {
		images, err := w.resolveAction(ActionPromptImages, sessionID)
		if err != nil {
			images = Strategy{Kind: StrategyPromptImagePaths}
		}
		content := queueContentFromPrompt(prompt, attachments, images.Kind == StrategyPromptImages)
		_, err = w.SubmitQueueItem(ctx, sessionID, content, QueueModeSteer)
		return err
	}
	strategy, err := w.Resolve(ActionSteer)
	if err != nil {
		return err
	}
	if strategy.Kind != StrategySteer {
		// The table's client-queue fallback belongs to the queue admission
		// path; a direct steer call must report the honest failure with the
		// negotiated capability's provenance instead of emulating a steer.
		return w.preferredUnavailable(ActionSteer, "")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	w.mu.Lock()
	busy := w.busy[sessionID]
	w.mu.Unlock()
	if !busy {
		return fmt.Errorf("steer session %s: no turn is in flight to steer", sessionID)
	}

	images, err := w.resolveAction(ActionPromptImages, sessionID)
	if err != nil {
		images = Strategy{Kind: StrategyPromptImagePaths}
	}
	payload := buildPromptPayload(prompt, attachments, images)

	if _, err := w.sendPrompt(ctx, acpsdk.PromptRequest{
		SessionId: acpsdk.SessionId(sessionID),
		Prompt:    payload.Blocks,
	}); err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		return fmt.Errorf("steer: %w", err)
	}
	return nil
}
