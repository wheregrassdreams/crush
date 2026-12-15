package dialog

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/question"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

func TestQuestionFormHeaderAndDecline(t *testing.T) {
	t.Parallel()

	s := styles.CharmtonePantera()
	form := NewQuestionForm(&s, question.Request{
		ID:           "batch-1",
		Title:        "Deployment details",
		Description:  "Tell me about the deployment\nSession: sess-1",
		AllowDecline: true,
		Questions: []question.Question{{
			ID:          "name",
			Type:        question.TypeFreeText,
			Text:        "Name",
			Description: "Required.",
		}},
	})
	plain := NewQuestionForm(&s, question.Request{
		ID: "batch-2",
		Questions: []question.Question{{
			ID:          "name",
			Type:        question.TypeFreeText,
			Text:        "Name",
			Description: "Required.",
		}},
	})
	require.Greater(t, form.Height(60), plain.Height(60), "header must reserve layout height")
	header := form.headerLines(60)
	require.NotEmpty(t, header)
	joined := ""
	for _, line := range header {
		joined += line + "\n"
	}
	require.Contains(t, joined, "Deployment details")
	require.Contains(t, joined, "Session: sess-1")

	declined, cancelled := false, false
	form.OnDecline = func() { declined = true }
	form.OnCancel = func() { cancelled = true }
	done, _ := form.HandleKey(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	require.True(t, done)
	require.True(t, declined)
	require.False(t, cancelled, "explicit decline must not be reported as cancel")

	// Without AllowDecline, ctrl+d is not treated as a decline action.
	declined = false
	plain.OnDecline = func() { declined = true }
	done, _ = plain.HandleKey(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	require.False(t, done)
	require.False(t, declined)
}

func TestFreeTextOptionalAndDefault(t *testing.T) {
	t.Parallel()
	s := styles.CharmtonePantera()

	optional := NewFreeText(&s, question.Question{
		ID:          "notes",
		Type:        question.TypeFreeText,
		Text:        "Notes",
		Description: "Optional.",
		Optional:    true,
	})
	done, _ := optional.HandleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, done, "optional free text submits blank")
	require.Equal(t, question.Answer{QuestionID: "notes"}, optional.Response())

	required := NewFreeText(&s, question.Question{
		ID:          "name",
		Type:        question.TypeFreeText,
		Text:        "Name",
		Description: "Required.",
	})
	done, _ = required.HandleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.False(t, done, "required free text ignores an empty submit")

	withDefault := NewFreeText(&s, question.Question{
		ID:          "name",
		Type:        question.TypeFreeText,
		Text:        "Name",
		Description: "Required.",
		DefaultText: "api",
	})
	done, _ = withDefault.HandleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, done)
	require.Equal(t, "api", withDefault.Response().FillInText)
}

func TestSingleChoiceStrictAndDefault(t *testing.T) {
	t.Parallel()
	s := styles.CharmtonePantera()
	req := question.Question{
		ID:            "env",
		Type:          question.TypeSingleChoice,
		Text:          "Environment",
		Description:   "Required.",
		Strict:        true,
		DefaultValues: []string{"prod"},
		Choices: []question.Choice{
			{ID: "dev", Label: "dev"},
			{ID: "prod", Label: "prod"},
		},
	}
	d := NewSingleChoice(&s, req)
	require.Equal(t, 2, d.itemCount(), "strict choices must not append a fill-in")
	require.False(t, d.isFillIn())
	require.Equal(t, []string{"prod"}, d.Response().SelectedIDs)

	// Navigation wraps among declared choices only.
	d.HandleKey(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, 0, d.cursorIdx)
	done, _ := d.HandleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, done)
	require.Equal(t, []string{"dev"}, d.Response().SelectedIDs)

	// Optional choices include the skip choice and start on it by default.
	optional := NewSingleChoice(&s, question.Question{
		ID:            "plan",
		Type:          question.TypeSingleChoice,
		Text:          "Plan",
		Description:   "Optional.",
		Strict:        true,
		DefaultValues: []string{elicitationSkipChoiceIDForTest},
		Choices: []question.Choice{
			{ID: "free", Label: "Free"},
			{ID: elicitationSkipChoiceIDForTest, Label: "Leave blank"},
		},
	})
	done, _ = optional.HandleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, done)
	require.Equal(t, []string{elicitationSkipChoiceIDForTest}, optional.Response().SelectedIDs)
}

const elicitationSkipChoiceIDForTest = "\x00elicitation-skip"

func TestMultiChoiceStrictAndDefaults(t *testing.T) {
	t.Parallel()
	s := styles.CharmtonePantera()
	d := NewMultiChoice(&s, question.Question{
		ID:            "regions",
		Type:          question.TypeMultiChoice,
		Text:          "Regions",
		Description:   "Required.",
		Strict:        true,
		DefaultValues: []string{"eu"},
		Choices: []question.Choice{
			{ID: "us", Label: "us"},
			{ID: "eu", Label: "eu"},
		},
	})
	require.Equal(t, 2, d.itemCount())
	require.Equal(t, []string{"eu"}, d.Response().SelectedIDs)

	// The cursor starts on the first choice, so space adds it to the default.
	d.HandleKey(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	require.Equal(t, []string{"us", "eu"}, d.Response().SelectedIDs)
	done, _ := d.HandleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, done)
	require.Equal(t, []string{"us", "eu"}, d.Response().SelectedIDs)
}

func TestYesNoDefault(t *testing.T) {
	t.Parallel()
	s := styles.CharmtonePantera()

	yes := NewYesNo(&s, question.Question{
		ID:          "enabled",
		Type:        question.TypeYesNo,
		Text:        "Enabled?",
		Description: "Required.",
		DefaultText: "true",
	})
	require.NotNil(t, yes.Response().Yes)
	require.True(t, *yes.Response().Yes)

	no := NewYesNo(&s, question.Question{
		ID:          "enabled",
		Type:        question.TypeYesNo,
		Text:        "Enabled?",
		Description: "Required.",
		DefaultText: "false",
	})
	require.NotNil(t, no.Response().Yes)
	require.False(t, *no.Response().Yes)
}
