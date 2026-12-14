package workspace

import (
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/permission"
)

// acpPermissionRequest converts an ACP permission request into the domain
// type the approval dialog renders. It keeps the agent's options and the
// tool-call content, not just the title and path, so the review view can
// show the labels and diffs the agent actually sent.
func acpPermissionRequest(id string, req acpsdk.RequestPermissionRequest) permission.PermissionRequest {
	title := ""
	if v, ok := req.ToolCall.Title.Value(); ok {
		title = v
	}
	path := ""
	if locs, ok := req.ToolCall.Locations.Value(); ok && len(locs) > 0 {
		path = locs[0].Path
	}
	return permission.PermissionRequest{
		ID:          id,
		SessionID:   string(req.SessionId),
		ToolCallID:  id,
		ToolName:    title,
		Description: title,
		Path:        path,
		Options:     acpPermissionOptions(req.Options),
		ToolCall:    acpToolCall(req.ToolCall),
	}
}

// acpPermissionOptions maps the agent's options preserving their order and
// labels. An empty request yields nil so the dialog can tell "no options"
// apart from an option with an empty label.
func acpPermissionOptions(options []acpsdk.PermissionOption) []permission.PermissionOption {
	if len(options) == 0 {
		return nil
	}
	out := make([]permission.PermissionOption, len(options))
	for i, opt := range options {
		out[i] = permission.PermissionOption{
			ID:   string(opt.OptionId),
			Name: opt.Name,
			Kind: permission.OptionKind(opt.Kind),
		}
	}
	return out
}

// acpToolCall converts the tool-call update into the reviewable content.
// Only the fields the approval view needs are kept: text blocks, file
// diffs and terminal references.
func acpToolCall(update acpsdk.ToolCallUpdate) *permission.ToolCall {
	tc := &permission.ToolCall{}
	if v, ok := update.Title.Value(); ok {
		tc.Title = v
	}
	if v, ok := update.Kind.Value(); ok {
		tc.Kind = string(v)
	}
	if content, ok := update.Content.Value(); ok {
		for _, item := range content {
			switch {
			case item.Diff != nil:
				oldText := ""
				if item.Diff.OldText != nil {
					oldText = *item.Diff.OldText
				}
				tc.Content = append(tc.Content, permission.ToolCallContent{
					Type: permission.ToolCallContentDiff,
					Diff: &permission.ToolCallDiff{
						Path:    item.Diff.Path,
						OldText: oldText,
						NewText: item.Diff.NewText,
					},
				})
			case item.Content != nil && item.Content.Content.Text != nil:
				tc.Content = append(tc.Content, permission.ToolCallContent{
					Type: permission.ToolCallContentText,
					Text: item.Content.Content.Text.Text,
				})
			case item.Terminal != nil:
				tc.Content = append(tc.Content, permission.ToolCallContent{
					Type:       permission.ToolCallContentTerminal,
					TerminalID: string(item.Terminal.TerminalId),
				})
			}
		}
	}
	return tc
}

// acpOptionByID finds an option by the exact ID the agent advertised.
func acpOptionByID(options []acpsdk.PermissionOption, id string) (acpsdk.PermissionOption, bool) {
	if id == "" {
		return acpsdk.PermissionOption{}, false
	}
	for _, opt := range options {
		if string(opt.OptionId) == id {
			return opt, true
		}
	}
	return acpsdk.PermissionOption{}, false
}

// acpOptionForDecision picks the option for a binary allow/deny answer. It
// prefers the exact kind the decision asks for and only falls back to the
// agent's first option when it advertises no kind this client understands.
func acpOptionForDecision(options []acpsdk.PermissionOption, allow, persistent bool) acpsdk.PermissionOptionId {
	if len(options) == 0 {
		return ""
	}

	var kinds []acpsdk.PermissionOptionKind
	switch {
	case allow && persistent:
		kinds = []acpsdk.PermissionOptionKind{
			acpsdk.PermissionOptionKindAllowAlways,
			acpsdk.PermissionOptionKindAllowOnce,
		}
	case allow:
		kinds = []acpsdk.PermissionOptionKind{
			acpsdk.PermissionOptionKindAllowOnce,
			acpsdk.PermissionOptionKindAllowAlways,
		}
	case persistent:
		kinds = []acpsdk.PermissionOptionKind{
			acpsdk.PermissionOptionKindRejectAlways,
			acpsdk.PermissionOptionKindRejectOnce,
		}
	default:
		kinds = []acpsdk.PermissionOptionKind{
			acpsdk.PermissionOptionKindRejectOnce,
			acpsdk.PermissionOptionKindRejectAlways,
		}
	}
	for _, want := range kinds {
		for _, opt := range options {
			if opt.Kind == want {
				return opt.OptionId
			}
		}
	}

	// Some agents send a non-standard or missing kind. Match the kind and
	// label text as a last resort before falling back to the first option.
	needle := "reject"
	if allow {
		needle = "allow"
	}
	for _, opt := range options {
		text := strings.ToLower(string(opt.Kind) + " " + opt.Name)
		if strings.Contains(text, needle) {
			return opt.OptionId
		}
	}
	return options[0].OptionId
}

// acpOptionAllows reports whether selecting the option grants the request.
// Unknown kinds count as a rejection: the safe reading of a choice this
// client does not understand is that it does not approve the tool call.
func acpOptionAllows(opt acpsdk.PermissionOption) bool {
	switch opt.Kind {
	case acpsdk.PermissionOptionKindAllowOnce, acpsdk.PermissionOptionKindAllowAlways:
		return true
	case acpsdk.PermissionOptionKindRejectOnce, acpsdk.PermissionOptionKindRejectAlways:
		return false
	}
	text := strings.ToLower(string(opt.Kind) + " " + opt.Name)
	return strings.Contains(text, "allow") || strings.Contains(text, "approve")
}
