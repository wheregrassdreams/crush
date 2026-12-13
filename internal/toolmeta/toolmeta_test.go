package toolmeta

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// The JSON tags are the contract between the agent and the renderers. These
// round-trips would catch a tag changed while moving a type.
func TestParamsRoundTrip(t *testing.T) {
	t.Parallel()

	bash, err := json.Marshal(BashParams{Command: "echo hi", WorkingDir: "/tmp"})
	require.NoError(t, err)
	var gotBash BashParams
	require.NoError(t, json.Unmarshal(bash, &gotBash))
	require.Equal(t, "echo hi", gotBash.Command)
	require.Equal(t, "/tmp", gotBash.WorkingDir)

	edit, err := json.Marshal(MultiEditParams{FilePath: "a.go", Edits: []MultiEditOperation{{OldString: "a", NewString: "b"}}})
	require.NoError(t, err)
	var gotEdit MultiEditParams
	require.NoError(t, json.Unmarshal(edit, &gotEdit))
	require.Equal(t, "a.go", gotEdit.FilePath)
	require.Equal(t, "b", gotEdit.Edits[0].NewString)
}

func TestQuestionParamsAcceptsStringEncodedQuestions(t *testing.T) {
	t.Parallel()

	var got QuestionParams
	require.NoError(t, json.Unmarshal([]byte(`{"questions":"[{\"question\":\"q\",\"type\":\"free_text\",\"description\":\"d\"}]"}`), &got))
	require.Len(t, got.Questions, 1)
	require.Equal(t, "q", got.Questions[0].Question)
}

func TestMetadataRoundTrip(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(TodosResponseMetadata{Total: 2, Completed: 1})
	require.NoError(t, err)
	var got TodosResponseMetadata
	require.NoError(t, json.Unmarshal(raw, &got))
	require.Equal(t, 2, got.Total)
	require.Equal(t, 1, got.Completed)
}

func TestPermissionsRoundTrip(t *testing.T) {
	t.Parallel()

	params := EditPermissionsParams{FilePath: "a.go", OldContent: "old", NewContent: "new"}
	raw, err := json.Marshal(params)
	require.NoError(t, err)
	var got EditPermissionsParams
	require.NoError(t, json.Unmarshal(raw, &got))
	require.Equal(t, params, got)
}
