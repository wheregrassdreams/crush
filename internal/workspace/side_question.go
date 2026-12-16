package workspace

import (
	"context"
	"fmt"

	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandBtwFeature = "btw"

	sidebandBtwAskMethod    = "btw.ask"
	sidebandBtwCancelMethod = "btw.cancel"
)

// SideQuestionTurn is one completed side-thread question/answer pair. The
// client sends only recent completed pairs as follow-up context; the server
// carries the main-session context itself.
type SideQuestionTurn struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// SideQuestionHost is the optional capability for workspaces whose sideband
// connection negotiated the btw feature. Side questions run as auxiliary LLM
// calls: they never interrupt the main turn, enqueue prompts, or write
// session history.
type SideQuestionHost interface {
	// SideQuestionAvailable reports whether the active sideband connection
	// negotiated the ready btw feature and its services are available.
	SideQuestionAvailable() bool
	// AskSideQuestion asks a side question in the context of sessionID.
	// history carries recent completed side-thread pairs only. requestID is
	// client-generated so the caller can match and cancel the request.
	AskSideQuestion(ctx context.Context, sessionID, question string, history []SideQuestionTurn, requestID string) (string, error)
	// CancelSideQuestion asks the server to cancel an in-flight btw request.
	CancelSideQuestion(ctx context.Context, sessionID, requestID string) (bool, error)
}

type sidebandBtwAskParams struct {
	SessionID string             `json:"sessionId"`
	Question  string             `json:"question"`
	RequestID string             `json:"requestId,omitempty"`
	History   []SideQuestionTurn `json:"history,omitempty"`
}

type sidebandBtwAskResult struct {
	Answer string `json:"answer"`
}

type sidebandBtwCancelParams struct {
	SessionID string `json:"sessionId"`
	RequestID string `json:"requestId,omitempty"`
}

type sidebandBtwCancelResult struct {
	Cancelled bool `json:"cancelled"`
	Count     int  `json:"count,omitempty"`
}

// SideQuestionAvailable implements [SideQuestionHost]. Availability comes from
// the sideband handshake and feature manifest, never from an agent name or
// flavor.
func (w *ACPWorkspace) SideQuestionAvailable() bool {
	return w.SidebandFeatureAvailable(sidebandBtwFeature)
}

// AskSideQuestion implements [SideQuestionHost] by calling sideband btw.ask.
// The caller's context deadline bounds the request; the response never
// becomes a main transcript message or session history entry.
func (w *ACPWorkspace) AskSideQuestion(ctx context.Context, sessionID, question string, history []SideQuestionTurn, requestID string) (string, error) {
	client, ok := w.sidebandClientForFeature(sidebandBtwFeature)
	if !ok {
		return "", fmt.Errorf("%w: sideband %s feature is not active", sideband.ErrFeatureUnavailable, sidebandBtwFeature)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	params := sidebandBtwAskParams{
		SessionID: sessionID,
		Question:  question,
		RequestID: requestID,
	}
	if len(history) > 0 {
		params.History = append([]SideQuestionTurn(nil), history...)
	}
	var res sidebandBtwAskResult
	if err := client.Call(ctx, sidebandBtwAskMethod, params, &res); err != nil {
		return "", fmt.Errorf("sideband %s: %w", sidebandBtwAskMethod, err)
	}
	return res.Answer, nil
}

// CancelSideQuestion implements [SideQuestionHost] by calling sideband
// btw.cancel. It reports whether the server cancelled a matching request.
func (w *ACPWorkspace) CancelSideQuestion(ctx context.Context, sessionID, requestID string) (bool, error) {
	client, ok := w.sidebandClientForFeature(sidebandBtwFeature)
	if !ok {
		return false, fmt.Errorf("%w: sideband %s feature is not active", sideband.ErrFeatureUnavailable, sidebandBtwFeature)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	params := sidebandBtwCancelParams{SessionID: sessionID, RequestID: requestID}
	var res sidebandBtwCancelResult
	if err := client.Call(ctx, sidebandBtwCancelMethod, params, &res); err != nil {
		return false, fmt.Errorf("sideband %s: %w", sidebandBtwCancelMethod, err)
	}
	return res.Cancelled, nil
}
