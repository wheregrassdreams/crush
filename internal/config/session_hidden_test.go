package config

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOptionsSessionHiddenJSONRoundTrip(t *testing.T) {
	t.Parallel()

	opts := Options{SessionHidden: []string{"s-b", "s-a"}}
	data, err := json.Marshal(opts)
	require.NoError(t, err)
	require.Contains(t, string(data), `"session_hidden":["s-b","s-a"]`)

	var got Options
	require.NoError(t, json.Unmarshal(data, &got))
	require.Equal(t, opts.SessionHidden, got.SessionHidden)
}
