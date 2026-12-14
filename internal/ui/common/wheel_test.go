package common

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWheelLines(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		deltaY float64
		want   int
	}{
		{name: "no delta", deltaY: 0, want: 0},
		{name: "one unit down", deltaY: 1, want: 2},
		{name: "two units down", deltaY: 2, want: 4},
		{name: "three units down", deltaY: 3, want: 6},
		{name: "one unit up", deltaY: -1, want: -2},
		{name: "two units up", deltaY: -2, want: -4},
		{name: "half unit down", deltaY: 0.5, want: 1},
		{name: "half unit up", deltaY: -0.5, want: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, WheelLines(tt.deltaY))
		})
	}
}
