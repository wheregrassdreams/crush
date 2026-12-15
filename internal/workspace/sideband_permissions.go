package workspace

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandPermissionsFeature = "permissions"
	sidebandPermissionsChannel = "permissions"

	sidebandPermissionRefreshTimeout = 5 * time.Second
)

// Well-known DSH sideband permission preset ids.
const (
	// PermissionPresetReadOnly restricts the agent to read-only operations.
	PermissionPresetReadOnly = "read-only"
	// PermissionPresetWorkspaceWrite allows writes inside the workspace.
	PermissionPresetWorkspaceWrite = "workspace-write"
	// PermissionPresetDangerFullAccess removes the sandbox and prompts.
	PermissionPresetDangerFullAccess = "danger-full-access"
)

var (
	// ErrPermissionPresetsUnavailable reports that the sideband connection
	// does not provide the permissions feature or channel.
	ErrPermissionPresetsUnavailable = errors.New("permission presets are unavailable")
	// ErrPermissionPresetUnavailable reports that the requested preset is
	// unknown, reserved, or marked unavailable in the catalog.
	ErrPermissionPresetUnavailable = errors.New("permission preset is unavailable")
)

// PermissionPreset is one selectable permission preset from the sideband
// permissions catalog.
type PermissionPreset struct {
	ID          string
	Name        string
	Label       string
	Description string
	// Available is false when the sideband marked the preset unavailable.
	Available bool
}

// DisplayName returns the best user-facing label for the preset.
func (p PermissionPreset) DisplayName() string {
	for _, value := range []string{p.Label, p.Name, p.ID} {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// PermissionPresetCatalog is the sideband permission preset catalog cached by
// the workspace.
type PermissionPresetCatalog struct {
	Options        []PermissionPreset
	DefaultOptions []PermissionPreset
	DefaultPreset  string
	Current        string
}

// PermissionState is the effective sideband permission state for one session.
type PermissionState struct {
	SessionID string
	Current   string
	Option    *PermissionPreset
	Sandbox   string
	Approval  string
	Seq       int64
}

// PermissionPresetsUpdate announces that sideband permission presets or a
// session's effective permission state changed. The UI re-reads the cached
// state from [PermissionPresetHost].
type PermissionPresetsUpdate struct {
	SessionID      string
	CatalogChanged bool
	StateChanged   bool
	State          PermissionState
}

// ApprovalMetadata is sideband advisory metadata for a pending tool approval.
// It is an alias of [permission.ApprovalMetadata] so workspace events and the
// permission domain share one shape. It is presentation-only and never
// resolves a request.
type ApprovalMetadata = permission.ApprovalMetadata

// PermissionPresetHost is the optional capability for workspaces whose
// sideband connection provides permission presets. A frontend type-asserts for
// it and falls back to its existing mode picker when the sideband does not
// provide the permissions feature.
type PermissionPresetHost interface {
	// PermissionPresetCatalog returns the cached sideband catalog. It is
	// empty when the sideband permissions feature is unavailable.
	PermissionPresetCatalog() PermissionPresetCatalog
	// PermissionPresetState returns the cached effective permission state
	// for sessionID, or ok=false when no state has been fetched yet.
	PermissionPresetState(sessionID string) (PermissionState, bool)
	// SetPermissionPreset selects a preset through sideband permissions.set.
	SetPermissionPreset(ctx context.Context, sessionID, id string) error
}

// PermissionPresets returns the cached preset entries.
func (w *ACPWorkspace) PermissionPresets() []PermissionPreset {
	return w.PermissionPresetCatalog().Options
}

// PermissionPresetCatalog implements [PermissionPresetHost].
func (w *ACPWorkspace) PermissionPresetCatalog() PermissionPresetCatalog {
	w.permissionsMu.Lock()
	defer w.permissionsMu.Unlock()
	return clonePermissionCatalog(w.permissionCatalog)
}

// PermissionPresetState implements [PermissionPresetHost].
func (w *ACPWorkspace) PermissionPresetState(sessionID string) (PermissionState, bool) {
	w.permissionsMu.Lock()
	defer w.permissionsMu.Unlock()
	state, ok := w.permissionStates[sessionID]
	if !ok {
		return PermissionState{}, false
	}
	return clonePermissionState(state), true
}

// PermissionCurrent is a convenience alias for [PermissionPresetState].
func (w *ACPWorkspace) PermissionCurrent(sessionID string) (PermissionState, bool) {
	return w.PermissionPresetState(sessionID)
}

// SidebandPermissionsAvailable reports whether the active sideband connection
// negotiated the ready permissions feature and is subscribed to its channel.
func (w *ACPWorkspace) SidebandPermissionsAvailable() bool {
	w.sideband.mu.Lock()
	client := w.sideband.client
	w.sideband.mu.Unlock()
	return sidebandPermissionsAvailableFor(client)
}

// SetPermissionPreset implements [PermissionPresetHost]. Selection goes through
// sideband permissions.set and never sends an unsupported ACP
// session/set_mode request.
func (w *ACPWorkspace) SetPermissionPreset(ctx context.Context, sessionID, id string) error {
	sessionID = strings.TrimSpace(sessionID)
	id = strings.TrimSpace(id)
	if sessionID == "" {
		return fmt.Errorf("%w: session id is required", ErrPermissionPresetUnavailable)
	}
	if id == "" || id == "custom" {
		return fmt.Errorf("%w: %q", ErrPermissionPresetUnavailable, id)
	}
	client, ok := w.sidebandPermissionClient()
	if !ok {
		return fmt.Errorf("%w: sideband permissions is not active", ErrPermissionPresetsUnavailable)
	}
	if !w.permissionPresetSelectable(id) {
		return fmt.Errorf("%w: %q", ErrPermissionPresetUnavailable, id)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	result, err := client.PermissionsSet(ctx, sessionID, id)
	if err != nil {
		return fmt.Errorf("set permission preset %q: %w", id, err)
	}
	state := permissionStateFromSideband(result)
	if state.SessionID == "" {
		state.SessionID = sessionID
	}
	w.storePermissionState(state, true)
	return nil
}

func (w *ACPWorkspace) sidebandPermissionClient() (*sideband.Client, bool) {
	w.sideband.mu.Lock()
	client := w.sideband.client
	w.sideband.mu.Unlock()
	if !sidebandPermissionsAvailableFor(client) {
		return nil, false
	}
	return client, true
}

func sidebandPermissionsAvailableFor(client *sideband.Client) bool {
	if client == nil {
		return false
	}
	info := client.InitializeResult()
	feat, ok := info.Features[sidebandPermissionsFeature]
	if !ok || feat.State != "ready" {
		return false
	}
	negotiated := false
	for _, name := range info.NegotiatedFeatures {
		if name == sidebandPermissionsFeature {
			negotiated = true
			break
		}
	}
	if !negotiated {
		return false
	}
	sub := client.SubscribeResult()
	for _, channel := range sub.Channels {
		if channel == sidebandPermissionsChannel {
			return true
		}
	}
	return false
}

func (w *ACPWorkspace) permissionPresetSelectable(id string) bool {
	w.permissionsMu.Lock()
	defer w.permissionsMu.Unlock()
	if len(w.permissionCatalog.Options) == 0 {
		// The catalog has not been fetched (or the service is absent); let
		// the server validate the preset.
		return true
	}
	for _, option := range w.permissionCatalog.Options {
		if option.ID == id {
			return option.Available
		}
	}
	return false
}

func workspacePresetFromSideband(option sideband.PermissionPresetOption) PermissionPreset {
	name := option.Name
	if strings.TrimSpace(name) == "" {
		name = option.Value
	}
	return PermissionPreset{
		ID:          option.Value,
		Name:        name,
		Label:       option.Label,
		Description: option.Description,
		Available:   option.Selectable(),
	}
}

func catalogFromSideband(catalog sideband.PermissionCatalog) PermissionPresetCatalog {
	out := PermissionPresetCatalog{
		DefaultPreset: catalog.DefaultPreset,
		Current:       catalog.Current,
	}
	if len(catalog.Options) > 0 {
		out.Options = make([]PermissionPreset, 0, len(catalog.Options))
		for _, option := range catalog.Options {
			if strings.TrimSpace(option.Value) == "" {
				continue
			}
			out.Options = append(out.Options, workspacePresetFromSideband(option))
		}
	}
	if len(catalog.DefaultOptions) > 0 {
		out.DefaultOptions = make([]PermissionPreset, 0, len(catalog.DefaultOptions))
		for _, option := range catalog.DefaultOptions {
			if strings.TrimSpace(option.Value) == "" {
				continue
			}
			out.DefaultOptions = append(out.DefaultOptions, workspacePresetFromSideband(option))
		}
	}
	return out
}

func permissionStateFromSideband(state sideband.PermissionState) PermissionState {
	out := PermissionState{
		SessionID: state.SessionID,
		Current:   state.Current,
		Sandbox:   state.Sandbox,
		Approval:  state.Approval,
		Seq:       state.Seq,
	}
	if state.Option != nil && strings.TrimSpace(state.Option.Value) != "" {
		option := workspacePresetFromSideband(*state.Option)
		out.Option = &option
	}
	return out
}

func clonePermissionPresetSlice(in []PermissionPreset) []PermissionPreset {
	if len(in) == 0 {
		return nil
	}
	out := make([]PermissionPreset, len(in))
	copy(out, in)
	return out
}

func clonePermissionCatalog(catalog PermissionPresetCatalog) PermissionPresetCatalog {
	out := catalog
	out.Options = clonePermissionPresetSlice(catalog.Options)
	out.DefaultOptions = clonePermissionPresetSlice(catalog.DefaultOptions)
	return out
}

func clonePermissionState(state PermissionState) PermissionState {
	out := state
	if state.Option != nil {
		option := *state.Option
		out.Option = &option
	}
	return out
}

func (w *ACPWorkspace) observeSidebandPermissions(client *sideband.Client, reason string) {
	available := sidebandPermissionsAvailableFor(client)
	state := capability.Denied
	obsReason := reason
	if available {
		state = capability.Advertised
		if obsReason == "" {
			obsReason = "sideband permissions feature negotiated"
		}
	} else if obsReason == "" {
		obsReason = "sideband permissions feature was not negotiated"
	}
	w.setRuntimeCapability(capability.PermissionPresets, capability.Observation{
		State:  state,
		Source: capability.SourceSideband,
		Scope:  w.capabilityScope(),
		Reason: obsReason,
	})
}

// refreshSidebandPermissions fetches the catalog and current state for known
// sessions after connect/reconnect. Failures are debug-only: the sideband is
// optional and the UI falls back to its existing permission mode picker.
func (w *ACPWorkspace) refreshSidebandPermissions(client *sideband.Client) {
	if !sidebandPermissionsAvailableFor(client) {
		return
	}
	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, sidebandPermissionRefreshTimeout)
	defer cancel()

	catalog, err := client.PermissionsCatalog(reqCtx, "")
	if err != nil {
		slog.Debug("Sideband permissions catalog unavailable", "error", err)
		return
	}
	convertedCatalog := catalogFromSideband(catalog)

	sessions := w.permissionKnownSessions()
	states := make(map[string]PermissionState, len(sessions))
	for _, sessionID := range sessions {
		state, err := client.PermissionsCurrent(reqCtx, sessionID)
		if err != nil {
			slog.Debug("Sideband permissions state unavailable", "session", sessionID, "error", err)
			continue
		}
		converted := permissionStateFromSideband(state)
		if converted.SessionID == "" {
			converted.SessionID = sessionID
		}
		states[converted.SessionID] = converted
	}

	w.permissionsMu.Lock()
	changedCatalog := !permissionCatalogEqual(w.permissionCatalog, convertedCatalog)
	w.permissionCatalog = clonePermissionCatalog(convertedCatalog)
	for sessionID, state := range states {
		if w.permissionStates == nil {
			w.permissionStates = make(map[string]PermissionState)
		}
		w.permissionStates[sessionID] = clonePermissionState(state)
	}
	w.permissionsMu.Unlock()

	if changedCatalog || len(convertedCatalog.Options) > 0 {
		w.emit(PermissionPresetsUpdate{CatalogChanged: true})
	}
	for sessionID, state := range states {
		w.emit(PermissionPresetsUpdate{
			SessionID:    sessionID,
			StateChanged: true,
			State:        clonePermissionState(state),
		})
	}
}

func (w *ACPWorkspace) permissionKnownSessions() []string {
	w.mu.Lock()
	current := w.current
	seen := make(map[string]bool)
	if current != "" {
		seen[current] = true
	}
	for id := range w.sessions {
		if id != "" {
			seen[id] = true
		}
	}
	w.mu.Unlock()

	w.permissionsMu.Lock()
	for id := range w.permissionStates {
		if id != "" {
			seen[id] = true
		}
	}
	w.permissionsMu.Unlock()

	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (w *ACPWorkspace) requestPermissionStateRefresh(sessionID string) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	client, ok := w.sidebandPermissionClient()
	if !ok {
		return
	}
	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		reqCtx, cancel := context.WithTimeout(ctx, sidebandPermissionRefreshTimeout)
		defer cancel()
		state, err := client.PermissionsCurrent(reqCtx, sessionID)
		if err != nil {
			slog.Debug("Sideband permissions state unavailable", "session", sessionID, "error", err)
			return
		}
		if ctx.Err() != nil {
			return
		}
		w.sideband.mu.Lock()
		active := w.sideband.client == client
		w.sideband.mu.Unlock()
		if !active {
			return
		}
		converted := permissionStateFromSideband(state)
		if converted.SessionID == "" {
			converted.SessionID = sessionID
		}
		w.storePermissionState(converted, true)
	}()
}

func (w *ACPWorkspace) storePermissionState(state PermissionState, emit bool) {
	if state.SessionID == "" {
		return
	}
	w.permissionsMu.Lock()
	if w.permissionStates == nil {
		w.permissionStates = make(map[string]PermissionState)
	}
	w.permissionStates[state.SessionID] = clonePermissionState(state)
	w.permissionsMu.Unlock()
	if emit {
		w.emit(PermissionPresetsUpdate{
			SessionID:    state.SessionID,
			StateChanged: true,
			State:        clonePermissionState(state),
		})
	}
}

func permissionCatalogEqual(a, b PermissionPresetCatalog) bool {
	if a.DefaultPreset != b.DefaultPreset || a.Current != b.Current ||
		len(a.Options) != len(b.Options) || len(a.DefaultOptions) != len(b.DefaultOptions) {
		return false
	}
	for i := range a.Options {
		if a.Options[i] != b.Options[i] {
			return false
		}
	}
	for i := range a.DefaultOptions {
		if a.DefaultOptions[i] != b.DefaultOptions[i] {
			return false
		}
	}
	return true
}

func (w *ACPWorkspace) handleSidebandPermissionCatalogChanged(n sideband.PermissionCatalogChangedNotification) {
	catalog := catalogFromSideband(n.Catalog)
	w.permissionsMu.Lock()
	w.permissionCatalog = clonePermissionCatalog(catalog)
	// Refresh each cached session's option projection from the new catalog.
	for sessionID, state := range w.permissionStates {
		if state.Current == "" {
			continue
		}
		for _, option := range catalog.Options {
			if option.ID == state.Current {
				copied := option
				state.Option = &copied
				w.permissionStates[sessionID] = state
				break
			}
		}
	}
	w.permissionsMu.Unlock()
	w.emit(PermissionPresetsUpdate{CatalogChanged: true})
}

func (w *ACPWorkspace) handleSidebandPermissionChanged(n sideband.PermissionChangedNotification) {
	state := permissionStateFromSideband(sideband.PermissionState(n))
	if state.SessionID == "" {
		return
	}
	w.storePermissionState(state, true)
}

func (w *ACPWorkspace) handleSidebandApprovalRequest(n sideband.ApprovalRequestNotification) {
	meta := ApprovalMetadata{
		RequestID:     n.RequestID,
		SessionID:     n.SessionID,
		ToolName:      n.ToolName,
		CallID:        n.CallID,
		ApprovalID:    n.ApprovalID,
		Reason:        n.Reason,
		DisplayReason: n.DisplayReasonText(),
	}
	if meta.CallID == "" && meta.ApprovalID == "" {
		slog.Debug("Sideband: ignoring approval metadata without callId or approvalId", "requestId", meta.RequestID)
		return
	}
	w.permissionsMu.Lock()
	if w.approvalMetadataByCall == nil {
		w.approvalMetadataByCall = make(map[string]ApprovalMetadata)
	}
	if w.approvalMetadataByID == nil {
		w.approvalMetadataByID = make(map[string]ApprovalMetadata)
	}
	if meta.CallID != "" {
		w.approvalMetadataByCall[meta.CallID] = meta
	}
	if meta.ApprovalID != "" {
		w.approvalMetadataByID[meta.ApprovalID] = meta
	}
	w.permissionsMu.Unlock()

	w.permMu.Lock()
	for id, p := range w.pending {
		if p == nil {
			continue
		}
		if (meta.CallID != "" && id == meta.CallID) ||
			(meta.ApprovalID != "" && p.approvalID == meta.ApprovalID) {
			if meta.ApprovalID != "" {
				p.approvalID = meta.ApprovalID
			}
		}
	}
	w.permMu.Unlock()

	// Advisory only: notify the UI to enrich a matching pending dialog. Never
	// touch the pending resolution or answer an approval.
	w.emit(meta)
}

func (w *ACPWorkspace) approvalMetadataFor(callID, approvalID string) (ApprovalMetadata, bool) {
	w.permissionsMu.Lock()
	defer w.permissionsMu.Unlock()
	if callID != "" {
		if meta, ok := w.approvalMetadataByCall[callID]; ok {
			return meta, true
		}
	}
	if approvalID != "" {
		if meta, ok := w.approvalMetadataByID[approvalID]; ok {
			return meta, true
		}
	}
	if callID != "" {
		if meta, ok := w.approvalMetadataByID[callID]; ok {
			return meta, true
		}
	}
	if approvalID != "" {
		if meta, ok := w.approvalMetadataByCall[approvalID]; ok {
			return meta, true
		}
	}
	return ApprovalMetadata{}, false
}

func (w *ACPWorkspace) forgetApprovalMetadata(callID, approvalID string) {
	w.permissionsMu.Lock()
	defer w.permissionsMu.Unlock()
	if callID != "" {
		delete(w.approvalMetadataByCall, callID)
	}
	if approvalID != "" {
		delete(w.approvalMetadataByID, approvalID)
	}
	if callID != "" {
		delete(w.approvalMetadataByID, callID)
	}
	if approvalID != "" {
		delete(w.approvalMetadataByCall, approvalID)
	}
}

func (w *ACPWorkspace) clearSidebandPermissions() {
	w.permissionsMu.Lock()
	hadCatalog := len(w.permissionCatalog.Options) > 0
	hadState := len(w.permissionStates) > 0
	w.permissionCatalog = PermissionPresetCatalog{}
	w.permissionStates = make(map[string]PermissionState)
	w.approvalMetadataByCall = make(map[string]ApprovalMetadata)
	w.approvalMetadataByID = make(map[string]ApprovalMetadata)
	w.permissionsMu.Unlock()
	if hadCatalog || hadState {
		w.emit(PermissionPresetsUpdate{CatalogChanged: true})
	}
}
