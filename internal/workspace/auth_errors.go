package workspace

import (
	"errors"

	acpsdk "github.com/coder/acp-go-sdk"
)

// IsAuthRequired reports whether err is the ACP authentication-required
// error (-32000) returned by the agent.
func IsAuthRequired(err error) bool {
	var reqErr *acpsdk.RequestError
	if errors.As(err, &reqErr) {
		return reqErr.Code == -32000
	}
	return false
}
