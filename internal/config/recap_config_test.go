package config

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTUIOptionsIsRecapOnOpenEnabled(t *testing.T) {
	t.Parallel()

	var nilOpts *TUIOptions
	require.True(t, nilOpts.IsRecapOnOpenEnabled(), "nil options default on")
	require.True(t, (&TUIOptions{}).IsRecapOnOpenEnabled(), "unset pointer defaults on")

	off := false
	require.False(t, (&TUIOptions{RecapOnOpen: &off}).IsRecapOnOpenEnabled())
	on := true
	require.True(t, (&TUIOptions{RecapOnOpen: &on}).IsRecapOnOpenEnabled())
}

func TestTUIOptionsRecapOnOpenJSON(t *testing.T) {
	t.Parallel()

	off := false
	raw, err := json.Marshal(TUIOptions{RecapOnOpen: &off})
	require.NoError(t, err)
	require.JSONEq(t, `{"recap_on_open":false}`, string(raw))

	var decoded TUIOptions
	require.NoError(t, json.Unmarshal([]byte(`{"recap_on_open":false}`), &decoded))
	require.NotNil(t, decoded.RecapOnOpen)
	require.False(t, *decoded.RecapOnOpen)
	require.False(t, decoded.IsRecapOnOpenEnabled())

	unset := TUIOptions{}
	raw, err = json.Marshal(unset)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "recap_on_open")
	require.True(t, unset.IsRecapOnOpenEnabled())
}
