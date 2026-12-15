//go:build !windows

package sideband

import (
	"os"
	"strconv"
)

func processUID() string {
	return strconv.Itoa(os.Getuid())
}
