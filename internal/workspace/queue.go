package workspace

import (
	"context"
	"encoding/base64"
	"strings"
	"time"

	"github.com/charmbracelet/crush/internal/message"
)

// queueStrategy is how a prompt submitted while a turn is already running is
// handled.
type queueStrategy int

const (
	// queueClient holds the prompt in this process until the running
	// session/prompt returns. It is the fallback when the agent did not
	// negotiate the queue extension.
	queueClient queueStrategy = iota
	// queueNative hands the prompt directly to the agent through a
	// concurrent session/prompt. It is used only when the client declared
	// and the agent echoed _meta.crush.extensions "queue".
	queueNative
)

// queueStrategy resolves the busy-prompt strategy from the strategy table.
// Unknown and Denied both select the client-queue fallback; never treat an
// unobserved queue capability as native.
func (w *ACPWorkspace) queueStrategy() queueStrategy {
	strategy, err := w.Resolve(ActionQueue)
	if err == nil && strategy.Kind == StrategyNativeQueue {
		return queueNative
	}
	return queueClient
}

// nativeQueueEnabled reports whether busy prompts are submitted to the
// agent's negotiated queue instead of being held client-side.
func (w *ACPWorkspace) nativeQueueEnabled() bool {
	return w.queueStrategy() == queueNative
}

// queuedPrompt is one prompt submitted while the session was busy and the
// agent did not negotiate a native queue. The client holds the prompt and
// starts the next turn when the running session/prompt returns. The agent
// never sees a queued prompt until its turn begins.
type queuedPrompt struct {
	text        string
	attachments []message.Attachment
}

// enqueuePromptLocked appends a prompt behind the running turn. The caller
// holds w.mu. It is the fallback path for agents that did not negotiate the
// queue capability; [ACPWorkspace.run] chooses the native path first.
func (w *ACPWorkspace) enqueuePromptLocked(sessionID, prompt string, attachments []message.Attachment) {
	if w.queued == nil {
		w.queued = make(map[string][]queuedPrompt)
	}
	// Copy the attachment slice: the caller may reuse its backing array once
	// AgentRun returns the prompt as accepted.
	atts := append([]message.Attachment(nil), attachments...)
	w.queued[sessionID] = append(w.queued[sessionID], queuedPrompt{
		text:        prompt,
		attachments: atts,
	})
}

// nextQueuedPromptLocked removes and returns the next queued prompt for a
// session. The caller holds w.mu.
func (w *ACPWorkspace) nextQueuedPromptLocked(sessionID string) (queuedPrompt, bool) {
	pending := w.queued[sessionID]
	if len(pending) == 0 {
		return queuedPrompt{}, false
	}
	next := pending[0]
	if len(pending) == 1 {
		delete(w.queued, sessionID)
	} else {
		w.queued[sessionID] = pending[1:]
	}
	return next, true
}

// AgentQueuedPrompts returns how many prompts wait behind the session's
// running turn: client-held prompts plus native-queued turns behind the
// active head turn.
func (w *ACPWorkspace) AgentQueuedPrompts(sessionID string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	count := len(w.queued[sessionID])
	if turns := w.activeTurns[sessionID]; len(turns) > 1 {
		for _, turn := range turns[1:] {
			if !turn.cleared {
				count++
			}
		}
	}
	return count
}

// AgentQueuedPromptsList returns the queued prompt texts in submit order,
// including native-queued prompts the workspace has already submitted to an
// agent that owns its own queue. The queue pill shows them until each one
// starts its turn.
func (w *ACPWorkspace) AgentQueuedPromptsList(sessionID string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	pending := w.queued[sessionID]
	var native []string
	if turns := w.activeTurns[sessionID]; len(turns) > 1 {
		for _, turn := range turns[1:] {
			if !turn.cleared {
				native = append(native, turn.prompt)
			}
		}
	}
	if len(pending) == 0 && len(native) == 0 {
		return nil
	}
	out := make([]string, 0, len(pending)+len(native))
	for _, entry := range pending {
		out = append(out, entry.text)
	}
	out = append(out, native...)
	return out
}

// AgentClearQueue drops every queued prompt for a session. The running turn
// is untouched: only the work behind it is discarded. For native-queue
// agents the workspace can only stop showing the queued prompts; the agent
// already owns their execution.
func (w *ACPWorkspace) AgentClearQueue(sessionID string) {
	w.mu.Lock()
	delete(w.queued, sessionID)
	if turns := w.activeTurns[sessionID]; len(turns) > 1 {
		for _, turn := range turns[1:] {
			turn.cleared = true
		}
	}
	w.mu.Unlock()
}

// SteerHost is the optional capability for workspaces whose agent can accept
// a steering message while a turn is running. ACPWorkspace routes it through
// the sideband queue feature when ready (queue.submit mode steer) and falls
// back to the negotiated ACP _meta steer extension otherwise. An unavailable
// steer is never emulated with a client-queued prompt.
type SteerHost interface {
	// AgentSteer injects a message into the session's running turn. It
	// returns a capability.UnavailableError with provenance when neither the
	// sideband queue nor the negotiated "steer" extension is available, and
	// does not enqueue or emulate a prompt.
	AgentSteer(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) error
}

// Queue placement values reported by the sideband queue feature.
const (
	QueuePlacementQueued   = "queued"
	QueuePlacementSteering = "steering"
	QueuePlacementContext  = "context"
)

// Queue submission modes accepted by queue.submit.
const (
	QueueModeQueue = "queue"
	QueueModeSteer = "steer"
)

// Queue item mutation actions accepted by queue.update.
const (
	QueueActionEdit   = "edit"
	QueueActionRemove = "remove"
	QueueActionSteer  = "steer"
)

// QueueContentPart is one prompt content part. Text parts carry Text; image
// parts carry MediaType, base64 Data and Name when submitted, or an admitted
// AttachmentID when read back from a snapshot.
type QueueContentPart struct {
	Type         string `json:"type"`
	Text         string `json:"text,omitempty"`
	MediaType    string `json:"mediaType,omitempty"`
	Data         string `json:"data,omitempty"`
	Name         string `json:"name,omitempty"`
	AttachmentID string `json:"attachmentId,omitempty"`
}

// QueueAttachmentSummary describes one non-text part without its bytes.
type QueueAttachmentSummary struct {
	Type         string `json:"type"`
	AttachmentID string `json:"attachmentId,omitempty"`
	MediaType    string `json:"mediaType,omitempty"`
	Name         string `json:"name,omitempty"`
	Bytes        int64  `json:"bytes,omitempty"`
	Width        int    `json:"width,omitempty"`
	Height       int    `json:"height,omitempty"`
}

// QueueItemSummary is the display summary of a queued item.
type QueueItemSummary struct {
	Text        string
	Attachments []QueueAttachmentSummary
	BlockTypes  []string
}

// QueueItem is one pending item in an agent's native queue/inbox. It is a
// snapshot projection; the agent remains authoritative for its state.
type QueueItem struct {
	ID        string
	SessionID string
	Placement string
	Mode      string
	RPCID     string
	// SourceKind and SourceForm mirror the normalized message source reported
	// by the sideband queue. Empty SourceKind is the legacy shape for older
	// sidebands that did not report source metadata.
	SourceKind string
	SourceForm string
	// Internal marks context/notices that are delivered to the model but are
	// not user-authored prompts and must stay out of user queue UI/controls.
	Internal  bool
	Ordinal   int
	CreatedAt time.Time
	// Seq is the sideband notification sequence that last carried the
	// snapshot holding this item, when reported.
	Seq     int64
	Content []QueueContentPart
	Summary QueueItemSummary
}

// UserFacing reports whether the item is a user-authored prompt that may be
// shown and controlled in the user queue UI. Internal notices, context
// placement, and non-user source kinds are hidden; an empty source kind is
// accepted for backward compatibility with older snapshots.
func (item QueueItem) UserFacing() bool {
	if item.Internal || item.Placement == QueuePlacementContext {
		return false
	}
	switch item.SourceKind {
	case "", "user", "retry":
		return true
	default:
		return false
	}
}

// QueueSnapshot is the complete queue state for one session.
type QueueSnapshot struct {
	SessionID string
	Running   bool
	Items     []QueueItem
	Seq       int64
}

// QueueSubmitResult reports the outcome of queue.submit.
type QueueSubmitResult struct {
	Accepted  bool
	RequestID string
	ItemID    string
	Mode      string
	Duplicate bool
}

// QueueUpdate announces that the cached native queue changed. An empty
// SessionID means a global change (disconnect) that can affect every session.
type QueueUpdate struct {
	SessionID string
}

// QueueHost is the optional native queue capability a workspace implements
// when the sideband queue feature is available. A frontend type-asserts for
// it and falls back to the client prompt queue when the host is absent or
// unavailable. When a workspace has both the sideband queue and the ACP
// queue extension, busy queue submissions and steers prefer the sideband
// queue so items are visible and editable natively; there is no double
// enqueue into the client queue.
type QueueHost interface {
	// QueueAvailable reports whether the active connection negotiated the
	// ready queue feature and subscribed to its channel.
	QueueAvailable() bool
	// QueueItems returns the cached user-facing native queue items for
	// sessionID in delivery order, excluding internal/context notices. It
	// performs no IO.
	QueueItems(sessionID string) []QueueItem
	// RefreshQueue fetches the queue snapshot through queue.list and updates
	// the cache.
	RefreshQueue(ctx context.Context, sessionID string) error
	// SubmitQueueItem enqueues content with mode "queue" or "steer" through
	// queue.submit.
	SubmitQueueItem(ctx context.Context, sessionID string, content []QueueContentPart, mode string) (QueueSubmitResult, error)
	// UpdateQueueItem edits, removes or steers one pending user-facing item
	// through queue.update. content is required only for the edit action.
	// Internal items are rejected by the agent.
	UpdateQueueItem(ctx context.Context, sessionID, itemID, action string, content []QueueContentPart) error
	// ClearQueue clears pending user-facing prompts through queue.clear and
	// returns the server-reported cleared count. Internal notices are
	// preserved by the agent.
	ClearQueue(ctx context.Context, sessionID string) (int, error)
}

// NativeQueueHost is an alias for [QueueHost].
type NativeQueueHost = QueueHost

// QueueTextContent wraps text as a single text content part.
func QueueTextContent(text string) []QueueContentPart {
	return []QueueContentPart{{Type: "text", Text: text}}
}

// QueueContentFromPrompt converts a prompt and its attachments into sideband
// queue content parts. Image attachments are sent as base64 image parts and
// other attachments fall back to @path text lines.
func QueueContentFromPrompt(prompt string, attachments ...message.Attachment) []QueueContentPart {
	return queueContentFromPrompt(prompt, attachments, true)
}

func queueContentFromPrompt(prompt string, attachments []message.Attachment, imagesSupported bool) []QueueContentPart {
	text := prompt
	parts := make([]QueueContentPart, 0, 1+len(attachments))
	var images []QueueContentPart
	var fallbackImages []string
	pasted, others := splitPastedTextAttachments(attachments)
	for _, att := range others {
		if att.IsImage() && imagesSupported && len(att.Content) > 0 {
			images = append(images, QueueContentPart{
				Type:      "image",
				MediaType: att.MimeType,
				Data:      base64.StdEncoding.EncodeToString(att.Content),
				Name:      att.FileName,
			})
			continue
		}
		if att.IsImage() {
			fallbackImages = append(fallbackImages, att.FilePath)
			if imagesSupported && att.FilePath != "" {
				text += "\n\n@" + att.FilePath
			}
			continue
		}
		if att.FilePath != "" {
			text += "\n\n@" + att.FilePath
		}
	}
	if !imagesSupported && len(fallbackImages) > 0 {
		replacedPrompt, inline := replacePromptImageTokens(text, fallbackImages)
		text = replacedPrompt
		for i := inline; i < len(fallbackImages); i++ {
			if fallbackImages[i] != "" {
				text += "\n\n@" + fallbackImages[i]
			}
		}
	}
	text = expandPromptPastedTextTokens(text, pasted)
	if strings.TrimSpace(text) != "" {
		parts = append(parts, QueueContentPart{Type: "text", Text: text})
	}
	parts = append(parts, images...)
	return parts
}
