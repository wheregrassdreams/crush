package workspace

import (
	"os"
	"testing"
)

// TestMain turns on the mock agent's protocol echo so tests can assert what a
// session carried (system prompt, MCP count, model, mode). Normal runs of the
// agent answer plainly.
func TestMain(m *testing.M) {
	_ = os.Setenv("ACP_MOCK_META", "1")
	os.Exit(m.Run())
}
