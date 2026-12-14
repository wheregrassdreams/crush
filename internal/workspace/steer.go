package workspace

import (
	"context"
	"errors"
	"fmt"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/message"
)

// AgentSteer injects a prompt into an in-flight turn through the negotiated
// "steer" extension. It resolves the capability through the set first: when
// steer was not negotiated (declared but not echoed, or never observed) it
// reports why with provenance instead of emulating steering with the client
// queue. It does not create a new user message or a new assistant turn; the
// agent is responsible for folding the steer into the running turn.
func (w *ACPWorkspace) AgentSteer(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) error {
	obs := w.capabilitySet().Get(capability.Steer)
	if obs.State != capability.Advertised {
		return &capability.UnavailableError{
			Capability:  capability.Steer,
			Observation: obs,
		}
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

	payload := buildPromptPayload(prompt, attachments, w.capabilitySet().Bool(capability.PromptImages))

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
