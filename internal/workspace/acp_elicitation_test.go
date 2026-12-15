package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/question"
)

func elicitPtr[T any](v T) *T { return &v }

type elicitationResult struct {
	resp acpsdk.CreateElicitationResponse
	err  error
}

func newElicitationTestWorkspace() *ACPWorkspace {
	w := &ACPWorkspace{
		pendingElicitations: map[string]*pendingElicitation{},
		events:              make(chan tea.Msg, 64),
		elicitationTimeout:  5 * time.Second,
	}
	w.ctx = context.Background()
	return w
}

func startElicitation(ctx context.Context, w *ACPWorkspace, req acpsdk.CreateElicitationRequest) <-chan elicitationResult {
	ch := make(chan elicitationResult, 1)
	go func() {
		resp, err := w.handleElicitation(ctx, req)
		ch <- elicitationResult{resp: resp, err: err}
	}()
	return ch
}

func waitElicitationRequest(t *testing.T, w *ACPWorkspace) question.Request {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case raw := <-w.events:
			if ev, ok := raw.(pubsub.Event[question.Request]); ok {
				return ev.Payload
			}
		case <-deadline:
			t.Fatal("timed out waiting for an elicitation question request")
		}
	}
}

func waitElicitationResult(t *testing.T, ch <-chan elicitationResult) elicitationResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for elicitation handler result")
		return elicitationResult{}
	}
}

func TestClientCapabilitiesAdvertisesElicitation(t *testing.T) {
	t.Parallel()

	caps := clientCapabilities()
	require.NotNil(t, caps.Elicitation, "initialize must advertise elicitation support")
	require.NotNil(t, caps.Elicitation.Form, "form elicitation must be advertised")
	require.NotNil(t, caps.Elicitation.Url, "URL elicitation must be advertised")

	payload, err := json.Marshal(acpsdk.InitializeRequest{
		ProtocolVersion:    acpsdk.ProtocolVersionNumber,
		ClientCapabilities: caps,
	})
	require.NoError(t, err)
	require.Contains(t, string(payload), `"elicitation":{"form":{},"url":{}}`,
		"the initialize payload must carry the elicitation capability")
}

func TestElicitationFormSchemaMapping(t *testing.T) {
	t.Parallel()

	form := &acpsdk.CreateElicitationForm{
		Message: "Tell me about the deployment",
		Mode:    "form",
		Session: &acpsdk.ElicitationSessionScope{
			SessionId:  "sess-1",
			ToolCallId: elicitPtr(acpsdk.ToolCallId("call-9")),
		},
		RequestedSchema: acpsdk.ElicitationSchema{
			Type:        acpsdk.ElicitationSchemaTypeObject,
			Title:       elicitPtr("Deployment details"),
			Description: elicitPtr("Configure the release"),
			Required:    []string{"name", "environment", "enabled", "count", "ratio", "regions"},
			Properties: map[string]acpsdk.ElicitationPropertySchema{
				"name": {String: &acpsdk.ElicitationPropertySchemaString{
					Type:        "string",
					Title:       elicitPtr("Service name"),
					Description: elicitPtr("Lowercase service identifier"),
					Format:      elicitPtr(acpsdk.StringFormatEmail),
					MinLength:   elicitPtr(int64(3)),
					MaxLength:   elicitPtr(int64(40)),
					Default:     elicitPtr("api"),
				}},
				"environment": {String: &acpsdk.ElicitationPropertySchemaString{
					Type:    "string",
					Enum:    []string{"dev", "prod"},
					Default: elicitPtr("prod"),
				}},
				"plan": {String: &acpsdk.ElicitationPropertySchemaString{
					Type: "string",
					OneOf: []acpsdk.EnumOption{
						{Const: "free", Title: "Free", Description: elicitPtr("Community plan")},
						{Const: "pro", Title: "Pro"},
					},
				}},
				"enabled": {Boolean: &acpsdk.ElicitationPropertySchemaBoolean{
					Type:    "boolean",
					Default: elicitPtr(true),
				}},
				"count": {Integer: &acpsdk.ElicitationPropertySchemaInteger{
					Type:    "integer",
					Minimum: elicitPtr(int64(1)),
					Maximum: elicitPtr(int64(10)),
					Default: elicitPtr(int64(3)),
				}},
				"ratio": {Number: &acpsdk.ElicitationPropertySchemaNumber{
					Type:    "number",
					Default: elicitPtr(0.5),
				}},
				"regions": {Array: &acpsdk.ElicitationPropertySchemaArray{
					Type:     "array",
					MinItems: elicitPtr(int64(1)),
					Items: acpsdk.MultiSelectItems{
						String: &acpsdk.MultiSelectItemsString{
							Type: "string",
							Enum: []string{"us", "eu"},
						},
					},
					Default: []string{"us"},
				}},
				"labels": {Array: &acpsdk.ElicitationPropertySchemaArray{
					Type: "array",
					Items: acpsdk.MultiSelectItems{
						String: &acpsdk.MultiSelectItemsString{Type: "string"},
					},
					Default: []string{"blue", "green"},
				}},
				"optionalChoice": {String: &acpsdk.ElicitationPropertySchemaString{
					Type: "string",
					Enum: []string{"a", "b"},
				}},
			},
		},
	}

	batch, err := elicitationFormRequest("batch-1", form)
	require.NoError(t, err)
	require.Equal(t, "batch-1", batch.ID)
	require.Equal(t, "sess-1", batch.SessionID)
	require.Equal(t, "call-9", batch.ToolCallID)
	require.True(t, batch.AllowDecline)
	require.Equal(t, "Deployment details", batch.Title)
	require.Contains(t, batch.Description, "Tell me about the deployment")
	require.Contains(t, batch.Description, "Configure the release")
	require.Contains(t, batch.Description, "Session: sess-1")
	require.Contains(t, batch.Description, "Tool call: call-9")

	byID := make(map[string]question.Question, len(batch.Questions))
	for _, q := range batch.Questions {
		byID[q.ID] = q
	}
	require.Len(t, byID, 9)

	name := byID["name"]
	require.Equal(t, question.TypeFreeText, name.Type)
	require.Equal(t, "Service name", name.Label)
	require.Contains(t, name.Description, "Lowercase service identifier")
	require.Contains(t, name.Description, "email address")
	require.Contains(t, name.Description, "3 to 40 characters")
	require.Contains(t, name.Description, "Required.")
	require.Equal(t, "api", name.DefaultText)
	require.False(t, name.Optional)

	env := byID["environment"]
	require.Equal(t, question.TypeSingleChoice, env.Type)
	require.True(t, env.Strict)
	require.Equal(t, []question.Choice{
		{ID: "dev", Label: "dev"},
		{ID: "prod", Label: "prod"},
	}, env.Choices)
	require.Equal(t, []string{"prod"}, env.DefaultValues)

	plan := byID["plan"]
	require.Equal(t, question.TypeSingleChoice, plan.Type)
	require.True(t, plan.Optional)
	require.Equal(t, "free", plan.Choices[0].ID)
	require.Equal(t, "Free", plan.Choices[0].Label)
	require.Equal(t, "Community plan", plan.Choices[0].Description)
	require.Equal(t, elicitationSkipChoiceID, plan.Choices[len(plan.Choices)-1].ID)
	require.Equal(t, []string{elicitationSkipChoiceID}, plan.DefaultValues,
		"an optional choice without a default starts on the skip option")

	enabled := byID["enabled"]
	require.Equal(t, question.TypeYesNo, enabled.Type)
	require.Equal(t, "true", enabled.DefaultText)

	count := byID["count"]
	require.Equal(t, question.TypeFreeText, count.Type)
	require.Equal(t, "3", count.DefaultText)
	require.Contains(t, count.Description, "Range: 1 to 10")

	ratio := byID["ratio"]
	require.Equal(t, question.TypeFreeText, ratio.Type)
	require.Equal(t, "0.5", ratio.DefaultText)

	regions := byID["regions"]
	require.Equal(t, question.TypeMultiChoice, regions.Type)
	require.True(t, regions.Strict)
	require.Len(t, regions.Choices, 2)
	require.Equal(t, []string{"us"}, regions.DefaultValues)
	require.Contains(t, regions.Description, "Select at least 1 items")

	labels := byID["labels"]
	require.Equal(t, question.TypeFreeText, labels.Type)
	require.Equal(t, "blue, green", labels.DefaultText)
	require.Contains(t, labels.Description, "one value per line or comma-separated")

	optionalChoice := byID["optionalChoice"]
	require.True(t, optionalChoice.Optional)
	require.Contains(t, optionalChoice.Description, "Optional.")

	emptyBatch, err := elicitationFormRequest("empty", &acpsdk.CreateElicitationForm{
		Message: "Proceed?",
		Mode:    "form",
		RequestedSchema: acpsdk.ElicitationSchema{
			Type:       acpsdk.ElicitationSchemaTypeObject,
			Properties: map[string]acpsdk.ElicitationPropertySchema{},
		},
	})
	require.NoError(t, err)
	require.Len(t, emptyBatch.Questions, 1)
	require.Equal(t, question.TypeYesNo, emptyBatch.Questions[0].Type)
}

func TestElicitationFormUnsupportedSchemaDeclines(t *testing.T) {
	t.Parallel()

	_, err := elicitationFormRequest("bad", &acpsdk.CreateElicitationForm{
		Mode: "form",
		RequestedSchema: acpsdk.ElicitationSchema{
			Properties: map[string]acpsdk.ElicitationPropertySchema{
				"future": {Other: &acpsdk.ElicitationPropertySchemaOther{Type: "future"}},
			},
		},
	})
	require.Error(t, err)

	w := newElicitationTestWorkspace()
	ch := startElicitation(context.Background(), w, acpsdk.CreateElicitationRequest{
		Form: &acpsdk.CreateElicitationForm{
			Mode: "form",
			RequestedSchema: acpsdk.ElicitationSchema{
				Properties: map[string]acpsdk.ElicitationPropertySchema{
					"future": {Other: &acpsdk.ElicitationPropertySchemaOther{Type: "future"}},
				},
			},
		},
	})
	res := waitElicitationResult(t, ch)
	require.NoError(t, res.err)
	require.NotNil(t, res.resp.Decline)
	require.Equal(t, "decline", res.resp.Decline.Action)

	ch = startElicitation(context.Background(), w, acpsdk.CreateElicitationRequest{
		Other: &acpsdk.CreateElicitationOther{Mode: "_future"},
	})
	res = waitElicitationResult(t, ch)
	require.Error(t, res.err)
	var reqErr *acpsdk.RequestError
	require.True(t, errors.As(res.err, &reqErr))
}

func TestACPWorkspaceElicitationFormRoundTrip(t *testing.T) {
	t.Parallel()

	w := newElicitationTestWorkspace()
	req := acpsdk.CreateElicitationRequest{Form: &acpsdk.CreateElicitationForm{
		Message: "Configure the deployment",
		Mode:    "form",
		Session: &acpsdk.ElicitationSessionScope{SessionId: "sess-1"},
		RequestedSchema: acpsdk.ElicitationSchema{
			Type:     acpsdk.ElicitationSchemaTypeObject,
			Required: []string{"name", "environment", "enabled", "count", "ratio", "regions"},
			Properties: map[string]acpsdk.ElicitationPropertySchema{
				"name": {String: &acpsdk.ElicitationPropertySchemaString{
					Type: "string", Default: elicitPtr("old"),
				}},
				"environment": {String: &acpsdk.ElicitationPropertySchemaString{
					Type: "string", Enum: []string{"dev", "prod"},
				}},
				"enabled": {Boolean: &acpsdk.ElicitationPropertySchemaBoolean{Type: "boolean"}},
				"count":   {Integer: &acpsdk.ElicitationPropertySchemaInteger{Type: "integer"}},
				"ratio":   {Number: &acpsdk.ElicitationPropertySchemaNumber{Type: "number"}},
				"regions": {Array: &acpsdk.ElicitationPropertySchemaArray{
					Type: "array",
					Items: acpsdk.MultiSelectItems{String: &acpsdk.MultiSelectItemsString{
						Type: "string", Enum: []string{"us", "eu"},
					}},
				}},
				"notes": {String: &acpsdk.ElicitationPropertySchemaString{Type: "string"}},
			},
		},
	}}
	ch := startElicitation(context.Background(), w, req)
	batch := waitElicitationRequest(t, w)
	require.Equal(t, "sess-1", batch.SessionID)
	require.Equal(t, "Configure the deployment", batch.Title)
	require.Contains(t, batch.Description, "Session: sess-1")
	require.True(t, batch.AllowDecline)

	ok := w.QuestionAnswer(batch.ID, []question.Answer{
		{QuestionID: "name", FillInText: "api"},
		{QuestionID: "environment", SelectedIDs: []string{"prod"}},
		{QuestionID: "enabled", Yes: elicitPtr(true)},
		{QuestionID: "count", FillInText: "3"},
		{QuestionID: "ratio", FillInText: "1.5"},
		{QuestionID: "regions", SelectedIDs: []string{"eu", "us"}},
		{QuestionID: "notes", FillInText: ""},
	})
	require.True(t, ok, "the pending elicitation must resolve")
	require.False(t, w.QuestionAnswer(batch.ID, []question.Answer{
		{QuestionID: "name", FillInText: "stale"},
	}), "a resolved batch must not resolve twice")

	res := waitElicitationResult(t, ch)
	require.NoError(t, res.err)
	require.NotNil(t, res.resp.Accept)
	require.Equal(t, "accept", res.resp.Accept.Action)
	content := res.resp.Accept.Content
	require.Equal(t, "api", string(*content["name"].String))
	require.Equal(t, "prod", string(*content["environment"].String))
	require.Equal(t, true, bool(*content["enabled"].Boolean))
	require.Equal(t, int64(3), int64(*content["count"].Integer))
	require.InDelta(t, 1.5, float64(*content["ratio"].Number), 0.0001)
	require.Equal(t, acpsdk.ElicitationContentValueStringArray{"eu", "us"}, *content["regions"].StringArray)
	_, hasNotes := content["notes"]
	require.False(t, hasNotes, "an empty optional field is omitted from content")

	raw, err := json.Marshal(res.resp)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"count":3`)
	require.Contains(t, string(raw), `"enabled":true`)
	require.Contains(t, string(raw), `"ratio":1.5`)

	w.elicitMu.Lock()
	require.Empty(t, w.pendingElicitations)
	w.elicitMu.Unlock()
}

func TestACPWorkspaceElicitationInvalidAnswersDecline(t *testing.T) {
	t.Parallel()

	req := acpsdk.CreateElicitationRequest{Form: &acpsdk.CreateElicitationForm{
		Mode:    "form",
		Message: "Form",
		RequestedSchema: acpsdk.ElicitationSchema{
			Required: []string{"email", "count", "choice", "tags"},
			Properties: map[string]acpsdk.ElicitationPropertySchema{
				"email": {String: &acpsdk.ElicitationPropertySchemaString{
					Type: "string", Format: elicitPtr(acpsdk.StringFormatEmail),
				}},
				"count": {Integer: &acpsdk.ElicitationPropertySchemaInteger{Type: "integer"}},
				"choice": {String: &acpsdk.ElicitationPropertySchemaString{
					Type: "string", Enum: []string{"a", "b"},
				}},
				"tags": {Array: &acpsdk.ElicitationPropertySchemaArray{
					Type: "array",
					Items: acpsdk.MultiSelectItems{String: &acpsdk.MultiSelectItemsString{
						Type: "string", Enum: []string{"x", "y"},
					}},
				}},
			},
		},
	}}

	cases := []struct {
		name    string
		answers []question.Answer
	}{
		{
			name: "missing required field",
			answers: []question.Answer{
				{QuestionID: "email", FillInText: "a@example.com"},
				{QuestionID: "count", FillInText: "2"},
				{QuestionID: "choice", SelectedIDs: []string{"a"}},
			},
		},
		{
			name: "invalid email format",
			answers: []question.Answer{
				{QuestionID: "email", FillInText: "not-an-email"},
				{QuestionID: "count", FillInText: "2"},
				{QuestionID: "choice", SelectedIDs: []string{"a"}},
				{QuestionID: "tags", SelectedIDs: []string{"x"}},
			},
		},
		{
			name: "invalid integer",
			answers: []question.Answer{
				{QuestionID: "email", FillInText: "a@example.com"},
				{QuestionID: "count", FillInText: "two"},
				{QuestionID: "choice", SelectedIDs: []string{"a"}},
				{QuestionID: "tags", SelectedIDs: []string{"x"}},
			},
		},
		{
			name: "choice outside enum",
			answers: []question.Answer{
				{QuestionID: "email", FillInText: "a@example.com"},
				{QuestionID: "count", FillInText: "2"},
				{QuestionID: "choice", SelectedIDs: []string{"c"}},
				{QuestionID: "tags", SelectedIDs: []string{"x"}},
			},
		},
		{
			name: "array choice outside enum",
			answers: []question.Answer{
				{QuestionID: "email", FillInText: "a@example.com"},
				{QuestionID: "count", FillInText: "2"},
				{QuestionID: "choice", SelectedIDs: []string{"a"}},
				{QuestionID: "tags", SelectedIDs: []string{"z"}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ws := newElicitationTestWorkspace()
			ch := startElicitation(context.Background(), ws, req)
			batch := waitElicitationRequest(t, ws)
			require.True(t, ws.QuestionAnswer(batch.ID, tc.answers))
			res := waitElicitationResult(t, ch)
			require.NoError(t, res.err)
			require.NotNil(t, res.resp.Decline, "invalid answers must decline, not accept")
			require.Equal(t, "decline", res.resp.Decline.Action)
		})
	}
}

func TestElicitationStringFormats(t *testing.T) {
	t.Parallel()

	email := &acpsdk.ElicitationPropertySchemaString{Type: "string", Format: elicitPtr(acpsdk.StringFormatEmail)}
	require.NoError(t, validateElicitationString(*email, "user@example.com"))
	require.Error(t, validateElicitationString(*email, "user-at-example.com"))

	uri := &acpsdk.ElicitationPropertySchemaString{Type: "string", Format: elicitPtr(acpsdk.StringFormatUri)}
	require.NoError(t, validateElicitationString(*uri, "https://example.com/path"))
	require.Error(t, validateElicitationString(*uri, "not a uri"))

	date := &acpsdk.ElicitationPropertySchemaString{Type: "string", Format: elicitPtr(acpsdk.StringFormatDate)}
	require.NoError(t, validateElicitationString(*date, "2026-12-15"))
	require.Error(t, validateElicitationString(*date, "15/12/2026"))

	dateTime := &acpsdk.ElicitationPropertySchemaString{Type: "string", Format: elicitPtr(acpsdk.StringFormatDateTime)}
	require.NoError(t, validateElicitationString(*dateTime, "2026-12-15T11:30:00Z"))
	require.Error(t, validateElicitationString(*dateTime, "yesterday"))

	pattern := &acpsdk.ElicitationPropertySchemaString{Type: "string", Pattern: elicitPtr("^[a-z]+$")}
	require.NoError(t, validateElicitationString(*pattern, "abc"))
	require.Error(t, validateElicitationString(*pattern, "ABC"))
}

func TestACPWorkspaceElicitationDeclineCancelTimeout(t *testing.T) {
	t.Parallel()

	formReq := acpsdk.CreateElicitationRequest{Form: &acpsdk.CreateElicitationForm{
		Mode:    "form",
		Message: "Name?",
		RequestedSchema: acpsdk.ElicitationSchema{
			Required: []string{"name"},
			Properties: map[string]acpsdk.ElicitationPropertySchema{
				"name": {String: &acpsdk.ElicitationPropertySchemaString{Type: "string"}},
			},
		},
	}}

	t.Run("decline", func(t *testing.T) {
		t.Parallel()
		w := newElicitationTestWorkspace()
		ch := startElicitation(context.Background(), w, formReq)
		batch := waitElicitationRequest(t, w)
		require.True(t, w.QuestionDecline(batch.ID))
		require.False(t, w.QuestionDecline(batch.ID))
		res := waitElicitationResult(t, ch)
		require.NoError(t, res.err)
		require.NotNil(t, res.resp.Decline)
		require.Equal(t, "decline", res.resp.Decline.Action)
		require.Nil(t, res.resp.Accept)
	})

	t.Run("cancel", func(t *testing.T) {
		t.Parallel()
		w := newElicitationTestWorkspace()
		ch := startElicitation(context.Background(), w, formReq)
		batch := waitElicitationRequest(t, w)
		require.True(t, w.QuestionCancel(batch.ID))
		require.False(t, w.QuestionCancel(batch.ID))
		res := waitElicitationResult(t, ch)
		require.NoError(t, res.err)
		require.NotNil(t, res.resp.Cancel)
		require.Equal(t, "cancel", res.resp.Cancel.Action)
	})

	t.Run("timeout", func(t *testing.T) {
		t.Parallel()
		w := newElicitationTestWorkspace()
		w.elicitationTimeout = 25 * time.Millisecond
		ch := startElicitation(context.Background(), w, formReq)
		_ = waitElicitationRequest(t, w)
		res := waitElicitationResult(t, ch)
		require.NoError(t, res.err)
		require.NotNil(t, res.resp.Cancel)
		require.Equal(t, "cancel", res.resp.Cancel.Action)
		w.elicitMu.Lock()
		require.Empty(t, w.pendingElicitations)
		w.elicitMu.Unlock()
	})

	t.Run("context cancel", func(t *testing.T) {
		t.Parallel()
		w := newElicitationTestWorkspace()
		ctx, cancel := context.WithCancel(context.Background())
		ch := startElicitation(ctx, w, formReq)
		batch := waitElicitationRequest(t, w)
		cancel()
		res := waitElicitationResult(t, ch)
		require.NoError(t, res.err)
		require.NotNil(t, res.resp.Cancel)
		require.False(t, w.QuestionAnswer(batch.ID, nil))
	})

	t.Run("workspace cancel all", func(t *testing.T) {
		t.Parallel()
		w := newElicitationTestWorkspace()
		ch := startElicitation(context.Background(), w, formReq)
		_ = waitElicitationRequest(t, w)
		w.cancelAllElicitations()
		res := waitElicitationResult(t, ch)
		require.NoError(t, res.err)
		require.NotNil(t, res.resp.Cancel)
		w.elicitMu.Lock()
		require.Empty(t, w.pendingElicitations)
		w.elicitMu.Unlock()
	})
}

func TestACPWorkspaceElicitationConcurrentRequests(t *testing.T) {
	t.Parallel()

	w := newElicitationTestWorkspace()
	makeReq := func(sessionID, message string) acpsdk.CreateElicitationRequest {
		return acpsdk.CreateElicitationRequest{Form: &acpsdk.CreateElicitationForm{
			Mode:    "form",
			Message: message,
			Session: &acpsdk.ElicitationSessionScope{SessionId: acpsdk.SessionId(sessionID)},
			RequestedSchema: acpsdk.ElicitationSchema{
				Required: []string{"value"},
				Properties: map[string]acpsdk.ElicitationPropertySchema{
					"value": {String: &acpsdk.ElicitationPropertySchemaString{Type: "string"}},
				},
			},
		}}
	}
	ch1 := startElicitation(context.Background(), w, makeReq("sess-1", "First"))
	ch2 := startElicitation(context.Background(), w, makeReq("sess-2", "Second"))

	batches := map[string]question.Request{}
	for len(batches) < 2 {
		batch := waitElicitationRequest(t, w)
		batches[batch.SessionID] = batch
	}
	first, second := batches["sess-1"], batches["sess-2"]
	require.NotEqual(t, first.ID, second.ID)

	// Resolve out of order to prove answers are routed by batch ID.
	require.True(t, w.QuestionAnswer(second.ID, []question.Answer{{QuestionID: "value", FillInText: "two"}}))
	require.True(t, w.QuestionAnswer(first.ID, []question.Answer{{QuestionID: "value", FillInText: "one"}}))

	res1 := waitElicitationResult(t, ch1)
	res2 := waitElicitationResult(t, ch2)
	require.NoError(t, res1.err)
	require.NoError(t, res2.err)
	require.Equal(t, "one", string(*res1.resp.Accept.Content["value"].String))
	require.Equal(t, "two", string(*res2.resp.Accept.Content["value"].String))
}

func TestACPWorkspaceElicitationURL(t *testing.T) {
	t.Parallel()

	urlReq := acpsdk.CreateElicitationRequest{Url: &acpsdk.CreateElicitationUrl{
		Mode:          "url",
		ElicitationId: "elicit-1",
		Message:       "Sign in to continue",
		Url:           "https://example.com/auth?state=abc",
		Session:       &acpsdk.ElicitationSessionScope{SessionId: "sess-1"},
	}}

	t.Run("accept", func(t *testing.T) {
		t.Parallel()
		w := newElicitationTestWorkspace()
		ch := startElicitation(context.Background(), w, urlReq)
		batch := waitElicitationRequest(t, w)
		require.Equal(t, "sess-1", batch.SessionID)
		require.True(t, batch.AllowDecline)
		require.Contains(t, batch.Description, "Sign in to continue")
		require.Contains(t, batch.Description, "Session: sess-1")
		require.Len(t, batch.Questions, 1)
		q := batch.Questions[0]
		require.Equal(t, question.TypeYesNo, q.Type)
		require.Contains(t, q.Description, "https://example.com/auth?state=abc")
		require.Contains(t, q.Description, "Host: example.com")
		require.Equal(t, "false", q.DefaultText)

		require.True(t, w.QuestionAnswer(batch.ID, []question.Answer{{
			QuestionID: q.ID, Yes: elicitPtr(true),
		}}))
		res := waitElicitationResult(t, ch)
		require.NoError(t, res.err)
		require.NotNil(t, res.resp.Accept)
		require.Equal(t, "accept", res.resp.Accept.Action)
	})

	t.Run("no means decline", func(t *testing.T) {
		t.Parallel()
		w := newElicitationTestWorkspace()
		ch := startElicitation(context.Background(), w, urlReq)
		batch := waitElicitationRequest(t, w)
		require.True(t, w.QuestionAnswer(batch.ID, []question.Answer{{
			QuestionID: batch.Questions[0].ID, Yes: elicitPtr(false),
		}}))
		res := waitElicitationResult(t, ch)
		require.NoError(t, res.err)
		require.NotNil(t, res.resp.Decline)
		require.Equal(t, "decline", res.resp.Decline.Action)
	})

	t.Run("cancel", func(t *testing.T) {
		t.Parallel()
		w := newElicitationTestWorkspace()
		ch := startElicitation(context.Background(), w, urlReq)
		batch := waitElicitationRequest(t, w)
		require.True(t, w.QuestionCancel(batch.ID))
		res := waitElicitationResult(t, ch)
		require.NoError(t, res.err)
		require.NotNil(t, res.resp.Cancel)
		require.Equal(t, "cancel", res.resp.Cancel.Action)
	})

	t.Run("invalid url", func(t *testing.T) {
		t.Parallel()
		w := newElicitationTestWorkspace()
		ch := startElicitation(context.Background(), w, acpsdk.CreateElicitationRequest{
			Url: &acpsdk.CreateElicitationUrl{Mode: "url", ElicitationId: "e", Url: "not a url"},
		})
		res := waitElicitationResult(t, ch)
		require.Error(t, res.err)
		var reqErr *acpsdk.RequestError
		require.True(t, errors.As(res.err, &reqErr))
		require.Contains(t, strings.ToLower(res.err.Error()), "invalid")
	})
}
