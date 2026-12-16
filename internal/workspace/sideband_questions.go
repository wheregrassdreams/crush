package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/question"
	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandUserQuestionsFeature = "user-questions"
	sidebandUserQuestionsChannel = "user-questions"

	sidebandUserQuestionsRequestMethod   = "userQuestions/request"
	sidebandUserQuestionsResolvedMethod  = "userQuestions/resolved"
	sidebandUserQuestionsCancelledMethod = "userQuestions/cancelled"
)

type sidebandUserQuestionWait struct {
	CallID string `json:"callId,omitempty"`
	Timed  bool   `json:"timed,omitempty"`
}

type sidebandUserQuestionRequest struct {
	RequestID string                    `json:"requestId"`
	SessionID string                    `json:"sessionId,omitempty"`
	CallID    string                    `json:"callId,omitempty"`
	Wait      *sidebandUserQuestionWait `json:"wait,omitempty"`
	Timed     bool                      `json:"timed,omitempty"`
	Questions []sidebandUserQuestion    `json:"questions"`
	ExpiresAt int64                     `json:"expiresAt,omitempty"`
	TimeoutMs int64                     `json:"timeoutMs,omitempty"`
}

type sidebandUserQuestion struct {
	ID          string                       `json:"id"`
	Question    string                       `json:"question"`
	Header      string                       `json:"header,omitempty"`
	Detail      string                       `json:"detail,omitempty"`
	Options     []sidebandUserQuestionOption `json:"options,omitempty"`
	MultiSelect bool                         `json:"multiSelect,omitempty"`
	Intent      *sidebandUserQuestionIntent  `json:"intent,omitempty"`
}

type sidebandUserQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type sidebandUserQuestionIntent struct {
	Kind    string `json:"kind"`
	Approve string `json:"approve,omitempty"`
	Reject  string `json:"reject,omitempty"`
	Always  string `json:"always,omitempty"`
	CallID  string `json:"callId,omitempty"`
}

type sidebandUserQuestionNotification struct {
	RequestID string `json:"requestId"`
	SessionID string `json:"sessionId,omitempty"`
	CallID    string `json:"callId,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type sidebandQuestionAnswerItem struct {
	ID       string   `json:"id"`
	Selected []string `json:"selected"`
	Custom   string   `json:"custom,omitempty"`
}

type sidebandQuestionAnswerResult struct {
	Answers []sidebandQuestionAnswerItem `json:"answers"`
}

type sidebandQuestionCancelledResult struct {
	Cancelled bool `json:"cancelled"`
}

// sidebandQuestionSpec remembers how a DSH question was mapped so the UI
// answer can be translated back into DSH labels and custom text.
type sidebandQuestionSpec struct {
	id       string
	kind     question.Type
	labels   map[string]string
	yesLabel string
	noLabel  string
}

// pendingSidebandQuestion is one in-flight userQuestions/request held until
// the TUI answers, declines, or cancels it, or the server settles it.
type pendingSidebandQuestion struct {
	batchID   string
	requestID string
	sessionID string
	callID    string
	questions []sidebandQuestionSpec
	result    chan any
	once      sync.Once
}

func (p *pendingSidebandQuestion) resolve(result any) bool {
	resolved := false
	p.once.Do(func() {
		p.result <- result
		resolved = true
	})
	return resolved
}

// SidebandFeatureAvailable reports whether the active sideband connection
// negotiated a ready feature and, for user-questions, is subscribed to its
// notification channel. It is derived from the handshake only, never from the
// agent name.
func (w *ACPWorkspace) SidebandFeatureAvailable(feature string) bool {
	w.sideband.mu.Lock()
	client := w.sideband.client
	w.sideband.mu.Unlock()
	return sidebandClientFeatureAvailable(client, feature)
}

// sidebandClientFeatureAvailable checks handshake negotiation and, for
// features driven by a notification channel, that the channel is subscribed.
func sidebandClientFeatureAvailable(client *sideband.Client, feature string) bool {
	if client == nil {
		return false
	}
	info := client.InitializeResult()
	feat, ok := info.Features[feature]
	if !ok || feat.State != "ready" {
		return false
	}
	negotiated := false
	for _, name := range info.NegotiatedFeatures {
		if name == feature {
			negotiated = true
			break
		}
	}
	if !negotiated {
		return false
	}
	if (feature == sidebandJobsFeature || feature == sidebandGoalsFeature || feature == sidebandQueueFeature || feature == sidebandPlanFeature ||
		feature == sidebandRecapFeature || feature == sidebandBtwFeature || feature == sidebandSessionCutFeature) &&
		len(feat.Services) > 0 && !feat.ServicesAvailable {
		return false
	}
	channel := ""
	switch feature {
	case sidebandUserQuestionsFeature:
		channel = sidebandUserQuestionsChannel
	case sidebandCommandsFeature:
		channel = sidebandCommandsChannel
	case sidebandPermissionsFeature:
		channel = sidebandPermissionsChannel
	case sidebandJobsFeature:
		channel = sidebandJobsChannel
	case sidebandGoalsFeature:
		channel = sidebandGoalsChannel
	case sidebandSubagentsFeature:
		channel = sidebandSubagentsChannel
	case sidebandCompactionFeature:
		channel = sidebandCompactionChannel
	case sidebandSessionsFeature:
		channel = sidebandSessionsChannel
	case sidebandQueueFeature:
		channel = sidebandQueueChannel
	case sidebandPlanFeature:
		channel = sidebandPlanChannel
	}
	if channel != "" {
		sub := client.SubscribeResult()
		for _, subscribed := range sub.Channels {
			if subscribed == channel {
				return true
			}
		}
		return false
	}
	return true
}

// SidebandUserQuestionsAvailable reports whether the current sideband
// connection can deliver userQuestions/request prompts.
func (w *ACPWorkspace) SidebandUserQuestionsAvailable() bool {
	return w.SidebandFeatureAvailable(sidebandUserQuestionsFeature)
}

func sidebandInvalidParams(message string) *sideband.RPCError {
	return &sideband.RPCError{
		Code:    sideband.CodeInvalidParams,
		Message: message,
		Data:    json.RawMessage(`{"code":"INVALID_PARAMS"}`),
	}
}

// handleSidebandRequest is the sideband OnRequest callback. It runs off the
// sideband read loop, so a pending question never blocks notifications or
// responses.
func (w *ACPWorkspace) handleSidebandRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case sidebandUserQuestionsRequestMethod:
		return w.handleSidebandUserQuestionRequest(ctx, params)
	default:
		return nil, &sideband.RPCError{
			Code:    sideband.CodeMethodNotFound,
			Message: "Method not found: " + method,
		}
	}
}

// handleSidebandNotification processes server notifications that settle a
// pending question. It never double-resolves a batch already answered locally.
func (w *ACPWorkspace) handleSidebandNotification(method string, params json.RawMessage) {
	switch method {
	case sidebandCommandsChangedMethod:
		w.handleSidebandCommandsChanged()
	case sidebandJobsEventMethod:
		w.handleSidebandJobNotification(params)
	case sidebandGoalsUpdateMethod:
		w.handleSidebandGoalUpdate(params)
	case sidebandGoalsActivationMethod:
		w.handleSidebandGoalActivation(params)
	case sidebandSubagentsUpdateMethod:
		w.handleSidebandSubagentUpdate(params)
	case sidebandCompactionUpdateMethod:
		w.handleSidebandCompactionUpdate(params)
	case sidebandCompactionSummaryChunkMethod:
		w.handleSidebandCompactionSummaryChunk(params)
	case sidebandSessionsUpdatedMethod:
		w.handleSidebandSessionsUpdated(params)
	case sidebandQueueUpdatedMethod:
		w.handleSidebandQueueUpdated(params)
	case sidebandPlanUpdateMethod:
		w.handleSidebandPlanUpdate(params)
	case sidebandUserQuestionsResolvedMethod, sidebandUserQuestionsCancelledMethod:
		var notification sidebandUserQuestionNotification
		if err := json.Unmarshal(params, &notification); err != nil || notification.RequestID == "" {
			slog.Debug("Sideband: ignoring malformed userQuestions notification", "method", method, "error", err)
			return
		}
		reason := method
		if notification.Reason != "" {
			reason = method + ": " + notification.Reason
		}
		w.cancelSidebandQuestion(notification.RequestID, reason)
	}
}

func (w *ACPWorkspace) handleSidebandUserQuestionRequest(ctx context.Context, params json.RawMessage) (any, error) {
	var req sidebandUserQuestionRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, sidebandInvalidParams("userQuestions/request params must be an object: " + err.Error())
	}
	if strings.TrimSpace(req.RequestID) == "" {
		return nil, sidebandInvalidParams("requestId must be a non-empty string")
	}
	if len(req.Questions) == 0 {
		return nil, sidebandInvalidParams("questions must not be empty")
	}
	callID := req.CallID
	if callID == "" && req.Wait != nil {
		callID = req.Wait.CallID
	}
	if callID == "" {
		for _, item := range req.Questions {
			if item.Intent != nil && item.Intent.CallID != "" {
				callID = item.Intent.CallID
				break
			}
		}
	}

	batch := question.Request{
		ID:           req.RequestID,
		SessionID:    req.SessionID,
		ToolCallID:   callID,
		AllowDecline: true,
	}
	specs := make([]sidebandQuestionSpec, 0, len(req.Questions))
	for _, item := range req.Questions {
		mapped, spec, err := mapSidebandUserQuestion(item)
		if err != nil {
			return nil, sidebandInvalidParams(err.Error())
		}
		batch.Questions = append(batch.Questions, mapped)
		specs = append(specs, spec)
	}
	batch.Title = sidebandBatchTitle(req.Questions)

	if batch.SessionID != "" {
		w.noteTurnActivity(batch.SessionID)
	}
	p := &pendingSidebandQuestion{
		batchID:   batch.ID,
		requestID: req.RequestID,
		sessionID: batch.SessionID,
		callID:    callID,
		questions: specs,
		result:    make(chan any, 1),
	}
	if !w.registerSidebandQuestion(p) {
		slog.Debug("Sideband question request already pending", "requestId", req.RequestID)
		return sidebandQuestionCancelledResult{Cancelled: true}, nil
	}
	w.emit(pubsub.Event[question.Request]{Type: pubsub.CreatedEvent, Payload: batch})
	return w.waitForSidebandQuestion(ctx, &req, p)
}

func sidebandBatchTitle(questions []sidebandUserQuestion) string {
	for _, item := range questions {
		if header := strings.TrimSpace(item.Header); header != "" {
			return header
		}
	}
	for _, item := range questions {
		if item.Intent == nil {
			continue
		}
		switch item.Intent.Kind {
		case "plan-review":
			return "Plan review"
		case "approval":
			return "Approval"
		}
	}
	return ""
}

func mapSidebandUserQuestion(item sidebandUserQuestion) (question.Question, sidebandQuestionSpec, error) {
	if strings.TrimSpace(item.ID) == "" {
		return question.Question{}, sidebandQuestionSpec{}, fmt.Errorf("question id must be a non-empty string")
	}
	if strings.TrimSpace(item.Question) == "" {
		return question.Question{}, sidebandQuestionSpec{}, fmt.Errorf("question %q text must not be empty", item.ID)
	}
	q := question.Question{
		ID:          item.ID,
		Label:       item.Header,
		Text:        item.Question,
		Description: item.Detail,
	}
	spec := sidebandQuestionSpec{id: item.ID}
	if len(item.Options) == 0 {
		q.Type = question.TypeFreeText
		spec.kind = question.TypeFreeText
		return q, spec, nil
	}
	intentKind := ""
	if item.Intent != nil {
		intentKind = item.Intent.Kind
	}
	if !item.MultiSelect && intentKind != "plan-review" && intentKind != "approval" {
		if yesLabel, noLabel, ok := sidebandYesNoLabels(item.Options); ok {
			q.Type = question.TypeYesNo
			spec.kind = question.TypeYesNo
			spec.yesLabel = yesLabel
			spec.noLabel = noLabel
			parts := make([]string, 0, 1+len(item.Options))
			if strings.TrimSpace(item.Detail) != "" {
				parts = append(parts, item.Detail)
			}
			for _, opt := range item.Options {
				if desc := strings.TrimSpace(opt.Description); desc != "" {
					parts = append(parts, opt.Label+": "+desc)
				}
			}
			q.Description = strings.Join(parts, "\n\n")
			return q, spec, nil
		}
	}

	choices := make([]question.Choice, 0, len(item.Options))
	labels := make(map[string]string, len(item.Options))
	for i, opt := range item.Options {
		label := strings.TrimSpace(opt.Label)
		if label == "" {
			return question.Question{}, sidebandQuestionSpec{}, fmt.Errorf("question %q option %d label must not be empty", item.ID, i+1)
		}
		choices = append(choices, question.Choice{
			ID:          label,
			Label:       label,
			Description: opt.Description,
		})
		labels[label] = label
	}
	spec.labels = labels
	if item.MultiSelect {
		q.Type = question.TypeMultiChoice
		spec.kind = question.TypeMultiChoice
	} else {
		q.Type = question.TypeSingleChoice
		spec.kind = question.TypeSingleChoice
	}
	switch intentKind {
	case "plan-review", "approval":
		// These intents define fixed actions; custom text would not be a
		// valid approval/review decision.
		q.Strict = true
	}
	q.Choices = choices
	return q, spec, nil
}

func sidebandYesNoLabels(options []sidebandUserQuestionOption) (yesLabel, noLabel string, ok bool) {
	if len(options) != 2 {
		return "", "", false
	}
	for _, opt := range options {
		label := strings.TrimSpace(opt.Label)
		if strings.EqualFold(label, "yes") {
			yesLabel = label
		} else if strings.EqualFold(label, "no") {
			noLabel = label
		}
	}
	if yesLabel == "" || noLabel == "" {
		return "", "", false
	}
	return yesLabel, noLabel, true
}

func (w *ACPWorkspace) waitForSidebandQuestion(ctx context.Context, req *sidebandUserQuestionRequest, p *pendingSidebandQuestion) (any, error) {
	var timer *time.Timer
	var timeoutC <-chan time.Time
	if d, ok := sidebandQuestionTimeout(req); ok {
		timer = time.NewTimer(d)
		defer timer.Stop()
		timeoutC = timer.C
	}
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	var workspaceDone <-chan struct{}
	if w.ctx != nil {
		workspaceDone = w.ctx.Done()
	}

	select {
	case result := <-p.result:
		return result, nil
	case <-timeoutC:
		slog.Debug("Sideband user question timed out", "requestId", p.requestID)
		return w.cancelPendingSidebandQuestion(p), nil
	case <-ctxDone:
		return w.cancelPendingSidebandQuestion(p), nil
	case <-workspaceDone:
		return w.cancelPendingSidebandQuestion(p), nil
	case <-w.agentExitChan():
		return w.cancelPendingSidebandQuestion(p), nil
	}
}

func sidebandQuestionTimeout(req *sidebandUserQuestionRequest) (time.Duration, bool) {
	var timeout time.Duration
	have := false
	if req.TimeoutMs > 0 {
		timeout = time.Duration(req.TimeoutMs) * time.Millisecond
		have = true
	}
	if req.ExpiresAt > 0 {
		remaining := time.Until(time.UnixMilli(req.ExpiresAt))
		if !have || remaining < timeout {
			timeout = remaining
			have = true
		}
	}
	if !have {
		return 0, false
	}
	if timeout < 0 {
		timeout = 0
	}
	return timeout, true
}

func (w *ACPWorkspace) cancelPendingSidebandQuestion(p *pendingSidebandQuestion) any {
	cancelled := sidebandQuestionCancelledResult{Cancelled: true}
	if w.finishSidebandQuestion(p, cancelled) {
		return cancelled
	}
	return <-p.result
}

func (w *ACPWorkspace) registerSidebandQuestion(p *pendingSidebandQuestion) bool {
	w.sidebandQuestionMu.Lock()
	defer w.sidebandQuestionMu.Unlock()
	if w.pendingSidebandQuestions == nil {
		w.pendingSidebandQuestions = make(map[string]*pendingSidebandQuestion)
	}
	if _, ok := w.pendingSidebandQuestions[p.batchID]; ok {
		return false
	}
	w.pendingSidebandQuestions[p.batchID] = p
	return true
}

func (w *ACPWorkspace) takeSidebandQuestion(batchID string) *pendingSidebandQuestion {
	w.sidebandQuestionMu.Lock()
	defer w.sidebandQuestionMu.Unlock()
	p, ok := w.pendingSidebandQuestions[batchID]
	if ok {
		delete(w.pendingSidebandQuestions, batchID)
	}
	return p
}

func (w *ACPWorkspace) finishSidebandQuestion(p *pendingSidebandQuestion, result any) bool {
	if p == nil {
		return false
	}
	w.sidebandQuestionMu.Lock()
	if w.pendingSidebandQuestions[p.batchID] == p {
		delete(w.pendingSidebandQuestions, p.batchID)
	}
	w.sidebandQuestionMu.Unlock()
	if p.resolve(result) {
		w.announceSidebandQuestionResolved(p)
		return true
	}
	return false
}

func (w *ACPWorkspace) announceSidebandQuestionResolved(p *pendingSidebandQuestion) {
	w.emit(pubsub.Event[question.Notification]{
		Type: pubsub.CreatedEvent,
		Payload: question.Notification{
			BatchID:   p.batchID,
			SessionID: p.sessionID,
		},
	})
}

// resolveSidebandQuestionAnswer resolves a pending sideband question with the
// translated DSH answer batch. Invalid answers fail closed as a cancellation.
func (w *ACPWorkspace) resolveSidebandQuestionAnswer(batchID string, answers []question.Answer) bool {
	p := w.takeSidebandQuestion(batchID)
	if p == nil {
		return false
	}
	result, err := sidebandAnswerResultFor(p, answers)
	var payload any = result
	if err != nil {
		slog.Warn("Sideband question answer rejected; cancelling", "batch", batchID, "error", err)
		payload = sidebandQuestionCancelledResult{Cancelled: true}
	}
	w.finishSidebandQuestion(p, payload)
	return true
}

func (w *ACPWorkspace) cancelSidebandQuestion(batchID, reason string) bool {
	p := w.takeSidebandQuestion(batchID)
	if p == nil {
		return false
	}
	if reason != "" {
		slog.Debug("Cancelling sideband question", "batch", batchID, "reason", reason)
	}
	w.finishSidebandQuestion(p, sidebandQuestionCancelledResult{Cancelled: true})
	return true
}

// cancelAllSidebandQuestions cancels every pending sideband question without
// sending another answer, dismissing any open UI form.
func (w *ACPWorkspace) cancelAllSidebandQuestions(reason string) {
	w.sidebandQuestionMu.Lock()
	pending := w.pendingSidebandQuestions
	w.pendingSidebandQuestions = make(map[string]*pendingSidebandQuestion)
	w.sidebandQuestionMu.Unlock()
	for _, p := range pending {
		if reason != "" {
			slog.Debug("Cancelling pending sideband question", "batch", p.batchID, "reason", reason)
		}
		w.finishSidebandQuestion(p, sidebandQuestionCancelledResult{Cancelled: true})
	}
}

// cancelSidebandQuestionsForSession cancels pending sideband questions owned by
// one session when that session is closed or deleted.
func (w *ACPWorkspace) cancelSidebandQuestionsForSession(sessionID, reason string) {
	if sessionID == "" {
		return
	}
	w.sidebandQuestionMu.Lock()
	var pending []*pendingSidebandQuestion
	for batchID, p := range w.pendingSidebandQuestions {
		if p.sessionID != sessionID {
			continue
		}
		delete(w.pendingSidebandQuestions, batchID)
		pending = append(pending, p)
	}
	w.sidebandQuestionMu.Unlock()
	for _, p := range pending {
		if reason != "" {
			slog.Debug("Cancelling sideband question for closed session", "batch", p.batchID, "reason", reason)
		}
		w.finishSidebandQuestion(p, sidebandQuestionCancelledResult{Cancelled: true})
	}
}

func sidebandAnswerResultFor(p *pendingSidebandQuestion, answers []question.Answer) (sidebandQuestionAnswerResult, error) {
	byID := make(map[string]question.Answer, len(answers))
	for _, ans := range answers {
		byID[ans.QuestionID] = ans
	}
	items := make([]sidebandQuestionAnswerItem, 0, len(p.questions))
	for _, spec := range p.questions {
		ans, ok := byID[spec.id]
		if !ok {
			// DSH requires one item per question; a missing answer is a skip.
			ans = question.Answer{QuestionID: spec.id}
		}
		item, err := sidebandAnswerItemFor(spec, ans)
		if err != nil {
			return sidebandQuestionAnswerResult{}, fmt.Errorf("question %q: %w", spec.id, err)
		}
		items = append(items, item)
	}
	return sidebandQuestionAnswerResult{Answers: items}, nil
}

func sidebandAnswerItemFor(spec sidebandQuestionSpec, ans question.Answer) (sidebandQuestionAnswerItem, error) {
	item := sidebandQuestionAnswerItem{ID: spec.id, Selected: []string{}}
	custom := strings.TrimSpace(ans.FillInText)
	switch spec.kind {
	case question.TypeSingleChoice:
		// DSH single-select custom text overrides the selected option.
		if custom != "" {
			item.Custom = custom
			return item, nil
		}
		selected, err := sidebandSelectedLabels(spec, ans.SelectedIDs)
		if err != nil {
			return sidebandQuestionAnswerItem{}, err
		}
		if len(selected) > 1 {
			selected = selected[:1]
		}
		item.Selected = selected
	case question.TypeMultiChoice:
		selected, err := sidebandSelectedLabels(spec, ans.SelectedIDs)
		if err != nil {
			return sidebandQuestionAnswerItem{}, err
		}
		item.Selected = selected
		if custom != "" {
			item.Custom = custom
		}
	case question.TypeYesNo:
		if ans.Yes != nil {
			if *ans.Yes && spec.yesLabel != "" {
				item.Selected = []string{spec.yesLabel}
			} else if !*ans.Yes && spec.noLabel != "" {
				item.Selected = []string{spec.noLabel}
			}
		} else if custom != "" {
			item.Custom = custom
		}
	case question.TypeFreeText:
		if custom != "" {
			item.Custom = custom
		}
	}
	return item, nil
}

func sidebandSelectedLabels(spec sidebandQuestionSpec, selectedIDs []string) ([]string, error) {
	labels := make([]string, 0, len(selectedIDs))
	seen := make(map[string]bool, len(selectedIDs))
	for _, id := range selectedIDs {
		label, ok := spec.labels[id]
		if !ok {
			return nil, fmt.Errorf("%q is not an offered option", id)
		}
		if seen[label] {
			continue
		}
		seen[label] = true
		labels = append(labels, label)
	}
	return labels, nil
}
