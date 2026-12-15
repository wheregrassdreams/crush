package workspace

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/mail"
	neturl "net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/question"
)

const (
	// defaultElicitationTimeout is how long an unanswered elicitation may
	// block the agent before it is cancelled.
	defaultElicitationTimeout = 5 * time.Minute

	// elicitationSkipChoiceID marks the synthetic choice that lets a user
	// leave an optional single-choice elicitation field blank. The leading
	// NUL keeps it out of the way of any real enum value.
	elicitationSkipChoiceID = "\x00elicitation-skip"

	// elicitationConfirmQuestionID is used for a form schema with no
	// properties, which renders as a single accept/decline confirmation.
	elicitationConfirmQuestionID = "\x00elicitation-confirm"

	// elicitationURLQuestionID is the synthetic question ID for URL
	// elicitations.
	elicitationURLQuestionID = "url"
)

// pendingElicitation is one in-flight elicitation/create call held open
// until the TUI answers, declines, or cancels it.
type pendingElicitation struct {
	batchID   string
	sessionID string
	form      *acpsdk.CreateElicitationForm
	url       *acpsdk.CreateElicitationUrl
	result    chan acpsdk.CreateElicitationResponse
	once      sync.Once
}

// resolve delivers the first response to the waiting handler.
func (p *pendingElicitation) resolve(resp acpsdk.CreateElicitationResponse) bool {
	resolved := false
	p.once.Do(func() {
		p.result <- resp
		resolved = true
	})
	return resolved
}

// elicitationTimeoutFromEnv reads ACP_ELICITATION_TIMEOUT[_SECONDS|_MS],
// defaulting to five minutes.
func elicitationTimeoutFromEnv() time.Duration {
	return durationFromEnv(defaultElicitationTimeout,
		"ACP_ELICITATION_TIMEOUT",
		"ACP_ELICITATION_TIMEOUT_SECONDS",
		"ACP_ELICITATION_TIMEOUT_MS",
	)
}

func (w *ACPWorkspace) elicitationTimeoutOrDefault() time.Duration {
	if w.elicitationTimeout > 0 {
		return w.elicitationTimeout
	}
	return defaultElicitationTimeout
}

// handleElicitation bridges an ACP elicitation/create request to the TUI
// question form and blocks until the user answers, declines, cancels, or the
// request times out.
func (w *ACPWorkspace) handleElicitation(ctx context.Context, req acpsdk.CreateElicitationRequest) (acpsdk.CreateElicitationResponse, error) {
	switch {
	case req.Form != nil:
		return w.handleElicitationForm(ctx, req.Form)
	case req.Url != nil:
		return w.handleElicitationURL(ctx, req.Url)
	case req.Other != nil:
		return acpsdk.CreateElicitationResponse{}, acpsdk.NewInvalidParams(map[string]any{"mode": req.Other.Mode})
	default:
		return acpsdk.CreateElicitationResponse{}, acpsdk.NewInvalidParams(map[string]any{"mode": ""})
	}
}

func (w *ACPWorkspace) handleElicitationForm(ctx context.Context, form *acpsdk.CreateElicitationForm) (acpsdk.CreateElicitationResponse, error) {
	batch, err := elicitationFormRequest(w.nextID("elicit"), form)
	if err != nil {
		slog.Warn("ACP elicitation form unsupported; declining", "error", err)
		return elicitationDeclineResponse(), nil
	}
	if batch.SessionID != "" {
		w.noteTurnActivity(batch.SessionID)
	}
	p := &pendingElicitation{
		batchID:   batch.ID,
		sessionID: batch.SessionID,
		form:      form,
		result:    make(chan acpsdk.CreateElicitationResponse, 1),
	}
	if !w.registerElicitation(p) {
		return elicitationCancelResponse(), nil
	}
	w.emit(pubsub.Event[question.Request]{Type: pubsub.CreatedEvent, Payload: batch})
	return w.waitForElicitation(ctx, p)
}

func (w *ACPWorkspace) handleElicitationURL(ctx context.Context, req *acpsdk.CreateElicitationUrl) (acpsdk.CreateElicitationResponse, error) {
	parsed, err := neturl.Parse(req.Url)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return acpsdk.CreateElicitationResponse{}, acpsdk.NewInvalidParams(map[string]any{"url": req.Url})
	}
	batch := elicitationURLQuestionRequest(w.nextID("elicit"), req, parsed)
	if batch.SessionID != "" {
		w.noteTurnActivity(batch.SessionID)
	}
	p := &pendingElicitation{
		batchID:   batch.ID,
		sessionID: batch.SessionID,
		url:       req,
		result:    make(chan acpsdk.CreateElicitationResponse, 1),
	}
	if !w.registerElicitation(p) {
		return elicitationCancelResponse(), nil
	}
	w.emit(pubsub.Event[question.Request]{Type: pubsub.CreatedEvent, Payload: batch})
	return w.waitForElicitation(ctx, p)
}

func (w *ACPWorkspace) waitForElicitation(ctx context.Context, p *pendingElicitation) (acpsdk.CreateElicitationResponse, error) {
	timer := time.NewTimer(w.elicitationTimeoutOrDefault())
	defer timer.Stop()

	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	var workspaceDone <-chan struct{}
	if w.ctx != nil {
		workspaceDone = w.ctx.Done()
	}

	select {
	case resp := <-p.result:
		return resp, nil
	case <-timer.C:
		slog.Warn("ACP elicitation request timed out; cancelling", "batch", p.batchID)
		w.finishElicitation(p, elicitationCancelResponse())
		return elicitationCancelResponse(), nil
	case <-ctxDone:
		w.finishElicitation(p, elicitationCancelResponse())
		return elicitationCancelResponse(), nil
	case <-workspaceDone:
		w.finishElicitation(p, elicitationCancelResponse())
		return elicitationCancelResponse(), nil
	case <-w.agentExitChan():
		w.finishElicitation(p, elicitationCancelResponse())
		return elicitationCancelResponse(), nil
	}
}

func (w *ACPWorkspace) registerElicitation(p *pendingElicitation) bool {
	w.elicitMu.Lock()
	defer w.elicitMu.Unlock()
	if w.pendingElicitations == nil {
		w.pendingElicitations = make(map[string]*pendingElicitation)
	}
	if _, ok := w.pendingElicitations[p.batchID]; ok {
		return false
	}
	w.pendingElicitations[p.batchID] = p
	return true
}

func (w *ACPWorkspace) takeElicitation(batchID string) *pendingElicitation {
	w.elicitMu.Lock()
	defer w.elicitMu.Unlock()
	p, ok := w.pendingElicitations[batchID]
	if ok {
		delete(w.pendingElicitations, batchID)
	}
	return p
}

func (w *ACPWorkspace) finishElicitation(p *pendingElicitation, resp acpsdk.CreateElicitationResponse) {
	w.elicitMu.Lock()
	if w.pendingElicitations[p.batchID] == p {
		delete(w.pendingElicitations, p.batchID)
	}
	w.elicitMu.Unlock()
	if p.resolve(resp) {
		w.announceElicitationResolved(p)
	}
}

// cancelAllElicitations cancels every pending elicitation. Called when the
// workspace shuts down or the agent process exits so nothing stays stuck.
func (w *ACPWorkspace) cancelAllElicitations() {
	w.elicitMu.Lock()
	pending := w.pendingElicitations
	w.pendingElicitations = make(map[string]*pendingElicitation)
	w.elicitMu.Unlock()
	for _, p := range pending {
		if p.resolve(elicitationCancelResponse()) {
			w.announceElicitationResolved(p)
		}
	}
}

func (w *ACPWorkspace) announceElicitationResolved(p *pendingElicitation) {
	w.emit(pubsub.Event[question.Notification]{
		Type: pubsub.UpdatedEvent,
		Payload: question.Notification{
			BatchID:   p.batchID,
			SessionID: p.sessionID,
		},
	})
}

// QuestionAnswer resolves the pending elicitation or sideband question named
// by batchID. Invalid or incomplete elicitation answers are declined rather
// than accepted silently; invalid sideband answers fail closed as cancelled.
func (w *ACPWorkspace) QuestionAnswer(batchID string, answers []question.Answer) bool {
	if w.resolveSidebandQuestionAnswer(batchID, answers) {
		return true
	}
	p := w.takeElicitation(batchID)
	if p == nil {
		return false
	}
	var resp acpsdk.CreateElicitationResponse
	var err error
	switch {
	case p.form != nil:
		resp, err = elicitationFormResponse(p.form, answers)
	case p.url != nil:
		resp, err = elicitationURLResponse(p.url, answers)
	default:
		err = errors.New("elicitation has no mode")
	}
	if err != nil {
		slog.Warn("ACP elicitation answer rejected; declining", "batch", batchID, "error", err)
		resp = elicitationDeclineResponse()
	}
	if p.resolve(resp) {
		w.announceElicitationResolved(p)
	}
	return true
}

// QuestionCancel cancels the pending elicitation or sideband question named
// by batchID.
func (w *ACPWorkspace) QuestionCancel(batchID string) bool {
	if w.cancelSidebandQuestion(batchID, "cancelled") {
		return true
	}
	p := w.takeElicitation(batchID)
	if p == nil {
		return false
	}
	if p.resolve(elicitationCancelResponse()) {
		w.announceElicitationResolved(p)
	}
	return true
}

// QuestionDecline explicitly declines the pending elicitation or sideband
// question named by batchID.
func (w *ACPWorkspace) QuestionDecline(batchID string) bool {
	if w.cancelSidebandQuestion(batchID, "declined") {
		return true
	}
	p := w.takeElicitation(batchID)
	if p == nil {
		return false
	}
	if p.resolve(elicitationDeclineResponse()) {
		w.announceElicitationResolved(p)
	}
	return true
}

func elicitationAcceptResponse(content map[string]acpsdk.ElicitationContentValue) acpsdk.CreateElicitationResponse {
	return acpsdk.CreateElicitationResponse{
		Accept: &acpsdk.CreateElicitationAccept{Action: "accept", Content: content},
	}
}

func elicitationDeclineResponse() acpsdk.CreateElicitationResponse {
	return acpsdk.CreateElicitationResponse{Decline: &acpsdk.CreateElicitationDecline{Action: "decline"}}
}

func elicitationCancelResponse() acpsdk.CreateElicitationResponse {
	return acpsdk.CreateElicitationResponse{Cancel: &acpsdk.CreateElicitationCancel{Action: "cancel"}}
}

func elicitationScope(session *acpsdk.ElicitationSessionScope, req *acpsdk.ElicitationRequestScope) (sessionID, toolCallID, contextLine string) {
	if session != nil {
		sessionID = string(session.SessionId)
		if session.ToolCallId != nil {
			toolCallID = string(*session.ToolCallId)
		}
		parts := []string{"Session: " + sessionID}
		if toolCallID != "" {
			parts = append(parts, "Tool call: "+toolCallID)
		}
		return sessionID, toolCallID, strings.Join(parts, "\n")
	}
	if req != nil {
		switch {
		case req.RequestId.Str != nil:
			return "", "", "Request: " + string(*req.RequestId.Str)
		case req.RequestId.Number != nil:
			return "", "", "Request: " + strconv.FormatInt(int64(*req.RequestId.Number), 10)
		case req.RequestId.Null != nil:
			return "", "", "Request: null"
		}
	}
	return "", "", ""
}

func elicitationFormRequest(id string, form *acpsdk.CreateElicitationForm) (question.Request, error) {
	if form == nil {
		return question.Request{}, errors.New("nil elicitation form")
	}
	schema := form.RequestedSchema
	sessionID, toolCallID, contextLine := elicitationScope(form.Session, form.Request)
	title := strings.TrimSpace(form.Message)
	if schema.Title != nil && strings.TrimSpace(*schema.Title) != "" {
		title = strings.TrimSpace(*schema.Title)
	}
	if title == "" {
		title = "Agent needs your input"
	}
	var descParts []string
	if msg := strings.TrimSpace(form.Message); msg != "" && msg != title {
		descParts = append(descParts, msg)
	}
	if schema.Description != nil {
		if d := strings.TrimSpace(*schema.Description); d != "" && d != title {
			descParts = append(descParts, d)
		}
	}
	if contextLine != "" {
		descParts = append(descParts, contextLine)
	}
	batch := question.Request{
		ID:           id,
		SessionID:    sessionID,
		ToolCallID:   toolCallID,
		Title:        title,
		Description:  strings.Join(descParts, "\n\n"),
		AllowDecline: true,
	}

	if len(schema.Properties) == 0 {
		batch.Questions = []question.Question{{
			ID:          elicitationConfirmQuestionID,
			Type:        question.TypeYesNo,
			Label:       "Confirm",
			Text:        "Continue?",
			Description: "Choose Yes to accept or No to decline. Esc cancels.",
			DefaultText: "false",
		}}
		return batch, nil
	}

	required := make(map[string]bool, len(schema.Required))
	for _, name := range schema.Required {
		if _, ok := schema.Properties[name]; !ok {
			return question.Request{}, fmt.Errorf("required property %q is not defined", name)
		}
		required[name] = true
	}
	names := make([]string, 0, len(schema.Properties))
	for name := range schema.Properties {
		names = append(names, name)
	}
	sort.Strings(names)

	questions := make([]question.Question, 0, len(names))
	for _, name := range names {
		q, err := elicitationQuestion(name, schema.Properties[name], required[name])
		if err != nil {
			return question.Request{}, fmt.Errorf("property %q: %w", name, err)
		}
		questions = append(questions, q)
	}
	batch.Questions = questions
	return batch, nil
}

func elicitationQuestion(name string, prop acpsdk.ElicitationPropertySchema, required bool) (question.Question, error) {
	q := question.Question{ID: name, Optional: !required}
	switch {
	case prop.String != nil:
		s := prop.String
		q.Type = question.TypeFreeText
		title := derefString(s.Title)
		if title == "" {
			title = name
		}
		q.Label = title
		q.Text = title
		var parts []string
		if d := derefString(s.Description); d != "" {
			parts = append(parts, d)
		}
		choices, isChoice := elicitationStringChoices(s)
		if isChoice {
			q.Type = question.TypeSingleChoice
			q.Strict = true
			if !required {
				choices = append(choices, question.Choice{
					ID:          elicitationSkipChoiceID,
					Label:       "Leave blank",
					Description: "Skip this optional field.",
				})
			}
			q.Choices = choices
			if s.Default != nil && *s.Default != "" {
				if !hasChoice(choices, *s.Default) {
					return question.Question{}, fmt.Errorf("default %q is not one of the choices", *s.Default)
				}
				q.DefaultValues = []string{*s.Default}
				parts = append(parts, "Default: "+*s.Default+".")
			} else if !required {
				q.DefaultValues = []string{elicitationSkipChoiceID}
			}
			parts = append(parts, "Choose one option.")
		} else {
			if s.Default != nil {
				q.DefaultText = *s.Default
				parts = append(parts, "Default: "+*s.Default+".")
			}
			if hint := stringFormatHint(s.Format); hint != "" {
				parts = append(parts, hint)
			}
			if hint := stringLengthHint(s); hint != "" {
				parts = append(parts, hint)
			}
			if s.Pattern != nil && *s.Pattern != "" {
				parts = append(parts, "Pattern: "+*s.Pattern+".")
			}
		}
		q.Description = elicitationFieldDescription(parts, required)
		return q, nil

	case prop.Number != nil:
		n := prop.Number
		q.Type = question.TypeFreeText
		q.Label = questionLabel(name, n.Title)
		q.Text = q.Label
		var parts []string
		if d := derefString(n.Description); d != "" {
			parts = append(parts, d)
		}
		parts = append(parts, "Enter a number.")
		if n.Default != nil {
			q.DefaultText = strconv.FormatFloat(*n.Default, 'g', -1, 64)
			parts = append(parts, "Default: "+q.DefaultText+".")
		}
		if hint := numberRangeHint(n.Minimum, n.Maximum); hint != "" {
			parts = append(parts, hint)
		}
		q.Description = elicitationFieldDescription(parts, required)
		return q, nil

	case prop.Integer != nil:
		n := prop.Integer
		q.Type = question.TypeFreeText
		q.Label = questionLabel(name, n.Title)
		q.Text = q.Label
		var parts []string
		if d := derefString(n.Description); d != "" {
			parts = append(parts, d)
		}
		parts = append(parts, "Enter an integer.")
		if n.Default != nil {
			q.DefaultText = strconv.FormatInt(*n.Default, 10)
			parts = append(parts, "Default: "+q.DefaultText+".")
		}
		if n.Minimum != nil && n.Maximum != nil {
			parts = append(parts, fmt.Sprintf("Range: %d to %d.", *n.Minimum, *n.Maximum))
		} else if n.Minimum != nil {
			parts = append(parts, fmt.Sprintf("Minimum: %d.", *n.Minimum))
		} else if n.Maximum != nil {
			parts = append(parts, fmt.Sprintf("Maximum: %d.", *n.Maximum))
		}
		q.Description = elicitationFieldDescription(parts, required)
		return q, nil

	case prop.Boolean != nil:
		b := prop.Boolean
		q.Type = question.TypeYesNo
		q.Label = questionLabel(name, b.Title)
		q.Text = q.Label
		var parts []string
		if d := derefString(b.Description); d != "" {
			parts = append(parts, d)
		}
		if b.Default != nil {
			q.DefaultText = strconv.FormatBool(*b.Default)
			label := "No"
			if *b.Default {
				label = "Yes"
			}
			parts = append(parts, "Default: "+label+".")
		}
		q.Description = elicitationFieldDescription(parts, required)
		return q, nil

	case prop.Array != nil:
		a := prop.Array
		q.Label = questionLabel(name, a.Title)
		q.Text = q.Label
		var parts []string
		if d := derefString(a.Description); d != "" {
			parts = append(parts, d)
		}
		choices, hasChoices, err := elicitationArrayChoices(a)
		if err != nil {
			return question.Question{}, err
		}
		if hasChoices {
			q.Type = question.TypeMultiChoice
			q.Strict = true
			q.Choices = choices
			if len(a.Default) > 0 {
				for _, def := range a.Default {
					if !hasChoice(choices, def) {
						return question.Question{}, fmt.Errorf("default %q is not one of the choices", def)
					}
				}
				q.DefaultValues = append([]string(nil), a.Default...)
				parts = append(parts, "Default: "+strings.Join(a.Default, ", ")+".")
			}
			parts = append(parts, "Select at least one option.")
		} else {
			q.Type = question.TypeFreeText
			if len(a.Default) > 0 {
				q.DefaultText = strings.Join(a.Default, ", ")
				parts = append(parts, "Default: "+q.DefaultText+".")
			}
			parts = append(parts, "Enter one value per line or comma-separated.")
		}
		if a.MinItems != nil && a.MaxItems != nil {
			parts = append(parts, fmt.Sprintf("Select %d to %d items.", *a.MinItems, *a.MaxItems))
		} else if a.MinItems != nil {
			parts = append(parts, fmt.Sprintf("Select at least %d items.", *a.MinItems))
		} else if a.MaxItems != nil {
			parts = append(parts, fmt.Sprintf("Select at most %d items.", *a.MaxItems))
		}
		q.Description = elicitationFieldDescription(parts, required)
		return q, nil

	case prop.Other != nil:
		return question.Question{}, fmt.Errorf("unsupported property schema type %q", prop.Other.Type)
	default:
		return question.Question{}, errors.New("empty property schema")
	}
}

func elicitationURLQuestionRequest(id string, req *acpsdk.CreateElicitationUrl, parsed *neturl.URL) question.Request {
	sessionID, toolCallID, contextLine := elicitationScope(req.Session, req.Request)
	var descParts []string
	if msg := strings.TrimSpace(req.Message); msg != "" {
		descParts = append(descParts, msg)
	}
	if contextLine != "" {
		descParts = append(descParts, contextLine)
	}
	questionText := strings.TrimSpace(req.Message)
	if questionText == "" {
		questionText = "Open this URL in your browser, then confirm you opened it."
	}
	fieldDesc := []string{"URL: " + req.Url}
	if parsed.Host != "" {
		fieldDesc = append(fieldDesc, "Host: "+parsed.Host)
	}
	fieldDesc = append(fieldDesc, "Choose Yes after opening the URL, or No to decline. Esc cancels.")
	return question.Request{
		ID:           id,
		SessionID:    sessionID,
		ToolCallID:   toolCallID,
		Title:        "Agent requested a URL",
		Description:  strings.Join(descParts, "\n\n"),
		AllowDecline: true,
		Questions: []question.Question{{
			ID:          elicitationURLQuestionID,
			Type:        question.TypeYesNo,
			Label:       "Open URL",
			Text:        questionText,
			Description: strings.Join(fieldDesc, "\n\n"),
			DefaultText: "false",
		}},
	}
}

func elicitationFormResponse(form *acpsdk.CreateElicitationForm, answers []question.Answer) (acpsdk.CreateElicitationResponse, error) {
	if form == nil {
		return acpsdk.CreateElicitationResponse{}, errors.New("nil elicitation form")
	}
	byID := make(map[string]question.Answer, len(answers))
	for _, ans := range answers {
		byID[ans.QuestionID] = ans
	}
	schema := form.RequestedSchema
	if len(schema.Properties) == 0 {
		ans, ok := byID[elicitationConfirmQuestionID]
		if !ok || ans.Yes == nil {
			return acpsdk.CreateElicitationResponse{}, errors.New("missing confirmation answer")
		}
		if *ans.Yes {
			return elicitationAcceptResponse(map[string]acpsdk.ElicitationContentValue{}), nil
		}
		return elicitationDeclineResponse(), nil
	}

	required := make(map[string]bool, len(schema.Required))
	for _, name := range schema.Required {
		required[name] = true
	}
	names := make([]string, 0, len(schema.Properties))
	for name := range schema.Properties {
		names = append(names, name)
	}
	sort.Strings(names)

	content := make(map[string]acpsdk.ElicitationContentValue, len(names))
	for _, name := range names {
		prop := schema.Properties[name]
		ans, ok := byID[name]
		if !ok {
			if required[name] {
				return acpsdk.CreateElicitationResponse{}, fmt.Errorf("missing required field %q", name)
			}
			continue
		}
		value, present, err := elicitationContentValue(name, prop, ans, required[name])
		if err != nil {
			return acpsdk.CreateElicitationResponse{}, err
		}
		if present {
			content[name] = value
		}
	}
	return elicitationAcceptResponse(content), nil
}

func elicitationURLResponse(_ *acpsdk.CreateElicitationUrl, answers []question.Answer) (acpsdk.CreateElicitationResponse, error) {
	for _, ans := range answers {
		if ans.QuestionID != elicitationURLQuestionID {
			continue
		}
		if ans.Yes == nil {
			return acpsdk.CreateElicitationResponse{}, errors.New("missing URL confirmation answer")
		}
		if *ans.Yes {
			return elicitationAcceptResponse(nil), nil
		}
		return elicitationDeclineResponse(), nil
	}
	return acpsdk.CreateElicitationResponse{}, errors.New("missing URL confirmation answer")
}

func elicitationContentValue(name string, prop acpsdk.ElicitationPropertySchema, ans question.Answer, required bool) (acpsdk.ElicitationContentValue, bool, error) {
	switch {
	case prop.String != nil:
		s := prop.String
		if _, isChoice := elicitationStringChoices(s); isChoice {
			allowed, _ := elicitationStringChoices(s)
			allowedIDs := make(map[string]struct{}, len(allowed))
			for _, ch := range allowed {
				allowedIDs[ch.ID] = struct{}{}
			}
			var value string
			fromSelection := len(ans.SelectedIDs) > 0
			switch {
			case fromSelection:
				value = ans.SelectedIDs[0]
			case strings.TrimSpace(ans.FillInText) != "":
				value = strings.TrimSpace(ans.FillInText)
			}
			if value == elicitationSkipChoiceID {
				if required {
					return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q is required", name)
				}
				return acpsdk.ElicitationContentValue{}, false, nil
			}
			if !fromSelection && value == "" {
				if !required {
					return acpsdk.ElicitationContentValue{}, false, nil
				}
				return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q is required", name)
			}
			if _, ok := allowedIDs[value]; !ok {
				return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: %q is not an allowed choice", name, value)
			}
			if err := validateElicitationString(*s, value); err != nil {
				return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: %w", name, err)
			}
			return acpsdk.NewElicitationContentValueString(value), true, nil
		}
		value := strings.TrimSpace(ans.FillInText)
		if value == "" {
			if !required {
				return acpsdk.ElicitationContentValue{}, false, nil
			}
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q is required", name)
		}
		if err := validateElicitationString(*s, value); err != nil {
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: %w", name, err)
		}
		return acpsdk.NewElicitationContentValueString(value), true, nil

	case prop.Number != nil:
		n := prop.Number
		raw := strings.TrimSpace(ans.FillInText)
		if raw == "" {
			if !required {
				return acpsdk.ElicitationContentValue{}, false, nil
			}
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q is required", name)
		}
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: enter a valid number", name)
		}
		if n.Minimum != nil && value < *n.Minimum {
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: value is below the minimum", name)
		}
		if n.Maximum != nil && value > *n.Maximum {
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: value is above the maximum", name)
		}
		return acpsdk.NewElicitationContentValueNumber(value), true, nil

	case prop.Integer != nil:
		n := prop.Integer
		raw := strings.TrimSpace(ans.FillInText)
		if raw == "" {
			if !required {
				return acpsdk.ElicitationContentValue{}, false, nil
			}
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q is required", name)
		}
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: enter a valid integer", name)
		}
		if n.Minimum != nil && value < *n.Minimum {
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: value is below the minimum", name)
		}
		if n.Maximum != nil && value > *n.Maximum {
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: value is above the maximum", name)
		}
		return acpsdk.NewElicitationContentValueInteger(value), true, nil

	case prop.Boolean != nil:
		var value bool
		switch {
		case ans.Yes != nil:
			value = *ans.Yes
		case strings.TrimSpace(ans.FillInText) != "":
			parsed, err := strconv.ParseBool(strings.TrimSpace(ans.FillInText))
			if err != nil {
				return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: enter true or false", name)
			}
			value = parsed
		case !required:
			return acpsdk.ElicitationContentValue{}, false, nil
		default:
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q is required", name)
		}
		return acpsdk.NewElicitationContentValueBoolean(value), true, nil

	case prop.Array != nil:
		a := prop.Array
		choices, hasChoices, err := elicitationArrayChoices(a)
		if err != nil {
			return acpsdk.ElicitationContentValue{}, false, err
		}
		var items []string
		if hasChoices {
			allowed := make(map[string]struct{}, len(choices))
			for _, ch := range choices {
				allowed[ch.ID] = struct{}{}
			}
			selected := ans.SelectedIDs
			if len(selected) == 0 && strings.TrimSpace(ans.FillInText) != "" {
				selected = splitElicitationList(ans.FillInText)
			}
			skip := false
			seen := make(map[string]struct{}, len(selected))
			for _, id := range selected {
				if id == elicitationSkipChoiceID {
					skip = true
					continue
				}
				if _, ok := allowed[id]; !ok {
					return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: %q is not an allowed choice", name, id)
				}
				if _, dup := seen[id]; dup {
					continue
				}
				seen[id] = struct{}{}
				items = append(items, id)
			}
			if (len(items) == 0 || skip) && len(ans.SelectedIDs) == 0 {
				if !required {
					return acpsdk.ElicitationContentValue{}, false, nil
				}
				return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q requires at least one selection", name)
			}
		} else {
			raw := strings.TrimSpace(ans.FillInText)
			if raw == "" {
				if !required {
					return acpsdk.ElicitationContentValue{}, false, nil
				}
				return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q requires at least one value", name)
			}
			items = splitElicitationList(raw)
			if len(items) == 0 {
				if !required {
					return acpsdk.ElicitationContentValue{}, false, nil
				}
				return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q requires at least one value", name)
			}
		}
		if a.MinItems != nil && int64(len(items)) < *a.MinItems {
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: select at least %d items", name, *a.MinItems)
		}
		if a.MaxItems != nil && int64(len(items)) > *a.MaxItems {
			return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q: select at most %d items", name, *a.MaxItems)
		}
		return acpsdk.NewElicitationContentValueStringArray(items...), true, nil

	case prop.Other != nil:
		return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q has an unsupported schema type %q", name, prop.Other.Type)
	default:
		return acpsdk.ElicitationContentValue{}, false, fmt.Errorf("field %q has an empty schema", name)
	}
}

func elicitationStringChoices(s *acpsdk.ElicitationPropertySchemaString) ([]question.Choice, bool) {
	if len(s.OneOf) > 0 {
		choices := make([]question.Choice, 0, len(s.OneOf))
		for _, opt := range s.OneOf {
			label := strings.TrimSpace(opt.Title)
			if label == "" {
				label = opt.Const
			}
			description := ""
			if opt.Description != nil {
				description = strings.TrimSpace(*opt.Description)
			}
			choices = append(choices, question.Choice{
				ID:          opt.Const,
				Label:       label,
				Description: description,
			})
		}
		return choices, true
	}
	if len(s.Enum) > 0 {
		choices := make([]question.Choice, 0, len(s.Enum))
		for _, value := range s.Enum {
			choices = append(choices, question.Choice{ID: value, Label: value})
		}
		return choices, true
	}
	return nil, false
}

func elicitationArrayChoices(a *acpsdk.ElicitationPropertySchemaArray) ([]question.Choice, bool, error) {
	if a == nil {
		return nil, false, errors.New("nil array schema")
	}
	switch {
	case a.Items.Titled != nil:
		if len(a.Items.Titled.AnyOf) == 0 {
			return nil, false, errors.New("array items declare no choices")
		}
		choices := make([]question.Choice, 0, len(a.Items.Titled.AnyOf))
		for _, opt := range a.Items.Titled.AnyOf {
			label := strings.TrimSpace(opt.Title)
			if label == "" {
				label = opt.Const
			}
			description := ""
			if opt.Description != nil {
				description = strings.TrimSpace(*opt.Description)
			}
			choices = append(choices, question.Choice{
				ID:          opt.Const,
				Label:       label,
				Description: description,
			})
		}
		return choices, true, nil
	case a.Items.String != nil:
		if len(a.Items.String.Enum) == 0 {
			return nil, false, nil
		}
		choices := make([]question.Choice, 0, len(a.Items.String.Enum))
		for _, value := range a.Items.String.Enum {
			choices = append(choices, question.Choice{ID: value, Label: value})
		}
		return choices, true, nil
	case a.Items.Other != nil:
		return nil, false, fmt.Errorf("unsupported array item schema type %q", a.Items.Other.Type)
	default:
		return nil, false, errors.New("array items schema is missing")
	}
}

func elicitationFieldDescription(parts []string, required bool) string {
	if required {
		parts = append(parts, "Required.")
	} else {
		parts = append(parts, "Optional.")
	}
	return strings.Join(parts, "\n\n")
}

func questionLabel(name string, title *string) string {
	if t := derefString(title); t != "" {
		return t
	}
	return name
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func hasChoice(choices []question.Choice, id string) bool {
	for _, ch := range choices {
		if ch.ID == id {
			return true
		}
	}
	return false
}

func stringFormatHint(format *acpsdk.StringFormat) string {
	if format == nil {
		return ""
	}
	switch *format {
	case acpsdk.StringFormatEmail:
		return "Format: email address."
	case acpsdk.StringFormatUri:
		return "Format: URI (for example https://example.com)."
	case acpsdk.StringFormatDate:
		return "Format: date (YYYY-MM-DD)."
	case acpsdk.StringFormatDateTime:
		return "Format: date-time (ISO 8601)."
	default:
		return "Format: " + string(*format) + "."
	}
}

func stringLengthHint(s *acpsdk.ElicitationPropertySchemaString) string {
	switch {
	case s.MinLength != nil && s.MaxLength != nil:
		return fmt.Sprintf("Length: %d to %d characters.", *s.MinLength, *s.MaxLength)
	case s.MinLength != nil:
		return fmt.Sprintf("Minimum length: %d characters.", *s.MinLength)
	case s.MaxLength != nil:
		return fmt.Sprintf("Maximum length: %d characters.", *s.MaxLength)
	default:
		return ""
	}
}

func numberRangeHint(minimum, maximum *float64) string {
	switch {
	case minimum != nil && maximum != nil:
		return fmt.Sprintf("Range: %g to %g.", *minimum, *maximum)
	case minimum != nil:
		return fmt.Sprintf("Minimum: %g.", *minimum)
	case maximum != nil:
		return fmt.Sprintf("Maximum: %g.", *maximum)
	default:
		return ""
	}
}

func validateElicitationString(s acpsdk.ElicitationPropertySchemaString, value string) error {
	length := int64(utf8.RuneCountInString(value))
	if s.MinLength != nil && length < *s.MinLength {
		return fmt.Errorf("value must be at least %d characters", *s.MinLength)
	}
	if s.MaxLength != nil && length > *s.MaxLength {
		return fmt.Errorf("value must be at most %d characters", *s.MaxLength)
	}
	if s.Pattern != nil && *s.Pattern != "" {
		re, err := regexp.Compile(*s.Pattern)
		if err != nil {
			return fmt.Errorf("invalid pattern in schema: %w", err)
		}
		if !re.MatchString(value) {
			return errors.New("value does not match the required pattern")
		}
	}
	if s.Format != nil {
		switch *s.Format {
		case acpsdk.StringFormatEmail:
			addr, err := mail.ParseAddress(value)
			if err != nil || addr.Address != value || addr.Name != "" {
				return errors.New("enter a valid email address")
			}
		case acpsdk.StringFormatUri:
			parsed, err := neturl.Parse(value)
			if err != nil || parsed.Scheme == "" {
				return errors.New("enter a valid URI")
			}
		case acpsdk.StringFormatDate:
			if _, err := time.Parse("2006-01-02", value); err != nil {
				return errors.New("enter a valid date (YYYY-MM-DD)")
			}
		case acpsdk.StringFormatDateTime:
			if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
				return errors.New("enter a valid ISO 8601 date-time")
			}
		}
	}
	return nil
}

func splitElicitationList(raw string) []string {
	var items []string
	for _, line := range strings.Split(raw, "\n") {
		for _, part := range strings.Split(line, ",") {
			if value := strings.TrimSpace(part); value != "" {
				items = append(items, value)
			}
		}
	}
	return items
}
