package workspace

import (
	"context"
	"fmt"

	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandRecapFeature = "recap"

	sidebandRecapGenerateMethod = "recap.generate"
)

// RecapResult is the summary and optional suggested title returned by
// recap.generate.
type RecapResult struct {
	Summary string `json:"summary"`
	Title   string `json:"title,omitempty"`
}

// RecapHost is the optional capability for workspaces whose sideband
// connection negotiated the recap feature. Recap is an auxiliary LLM call:
// it never creates a main turn, writes session history, or touches the queue.
type RecapHost interface {
	// RecapAvailable reports whether the active sideband connection
	// negotiated the ready recap feature and its services are available.
	RecapAvailable() bool
	// GenerateRecap asks the sideband server to summarize sessionID. force
	// asks the server to bypass its own cache; the UI-side deadline bounds
	// the call and stale results are discarded by the caller.
	GenerateRecap(ctx context.Context, sessionID string, force bool) (RecapResult, error)
}

type sidebandRecapGenerateParams struct {
	SessionID string `json:"sessionId"`
	Force     bool   `json:"force,omitempty"`
}

type sidebandRecapGenerateResult struct {
	Summary string `json:"summary"`
	Title   string `json:"title"`
}

// RecapAvailable implements [RecapHost]. Availability comes from the sideband
// handshake and feature manifest, never from an agent name or flavor.
func (w *ACPWorkspace) RecapAvailable() bool {
	return w.SidebandFeatureAvailable(sidebandRecapFeature)
}

// GenerateRecap implements [RecapHost] by calling sideband recap.generate. The
// caller's context deadline is honored by sideband.Client.Call; no main turn
// or session history is touched.
func (w *ACPWorkspace) GenerateRecap(ctx context.Context, sessionID string, force bool) (RecapResult, error) {
	client, ok := w.sidebandClientForFeature(sidebandRecapFeature)
	if !ok {
		return RecapResult{}, fmt.Errorf("%w: sideband %s feature is not active", sideband.ErrFeatureUnavailable, sidebandRecapFeature)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	params := sidebandRecapGenerateParams{SessionID: sessionID, Force: force}
	var res sidebandRecapGenerateResult
	if err := client.Call(ctx, sidebandRecapGenerateMethod, params, &res); err != nil {
		return RecapResult{}, fmt.Errorf("sideband %s: %w", sidebandRecapGenerateMethod, err)
	}
	return RecapResult{Summary: res.Summary, Title: res.Title}, nil
}

// sidebandClientForFeature returns the active sideband client when the given
// feature is negotiated and available.
func (w *ACPWorkspace) sidebandClientForFeature(feature string) (*sideband.Client, bool) {
	w.sideband.mu.Lock()
	client := w.sideband.client
	w.sideband.mu.Unlock()
	if !sidebandClientFeatureAvailable(client, feature) {
		return nil, false
	}
	return client, true
}
