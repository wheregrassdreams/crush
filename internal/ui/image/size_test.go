package image

import (
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/require"
)

var testCell = CellSize{Width: 8, Height: 16}

// TestFitCellsTinyImage verifies a tiny square image is raised to the shared
// minimum instead of collapsing to a single cell.
func TestFitCellsTinyImage(t *testing.T) {
	t.Parallel()

	cols, rows := FitCells(8, 8, 78, MaxThumbnailCols, MaxThumbnailRows, testCell)
	require.GreaterOrEqual(t, cols, MinThumbnailCols)
	require.GreaterOrEqual(t, rows, MinThumbnailRows)
	require.LessOrEqual(t, cols, MaxThumbnailCols)
	require.LessOrEqual(t, rows, MaxThumbnailRows)
	// Much larger than the one cell an unscaled 8x8 PNG used to occupy.
	require.GreaterOrEqual(t, cols*rows, MinThumbnailCols*MinThumbnailRows)
}

// TestFitCellsHugeImage verifies an oversized square image is capped on both
// axes while keeping its aspect ratio (square: cols = 2*rows).
func TestFitCellsHugeImage(t *testing.T) {
	t.Parallel()

	cols, rows := FitCells(4096, 4096, 78, MaxThumbnailCols, MaxThumbnailRows, testCell)
	require.Equal(t, MaxThumbnailRows, rows)
	require.Equal(t, 2*rows, cols, "a square image must use twice as many columns as rows for a 1:2 cell")
	require.LessOrEqual(t, cols, MaxThumbnailCols)
}

// TestFitCellsWideImage verifies a panoramic image is width-bound with a
// proportional height.
func TestFitCellsWideImage(t *testing.T) {
	t.Parallel()

	cols, rows := FitCells(1600, 400, 78, MaxThumbnailCols, MaxThumbnailRows, testCell)
	require.Equal(t, MaxThumbnailCols, cols)
	require.Equal(t, 5, rows, "40 cols x 8 px / (4:1 ratio) / 16 px per row = 5 rows")
}

// TestFitCellsTallImage verifies a portrait image is height-bound and its
// width recomputed from the aspect ratio.
func TestFitCellsTallImage(t *testing.T) {
	t.Parallel()

	cols, rows := FitCells(400, 1600, 78, MaxThumbnailCols, MaxThumbnailRows, testCell)
	require.Equal(t, MaxThumbnailRows, rows)
	require.Equal(t, 8, cols, "12 rows x 16 px x 1:4 ratio / 8 px per col = 6, raised to the minimum 8")
	require.GreaterOrEqual(t, cols, MinThumbnailCols)
}

// TestFitCellsNarrowAvailable verifies the available width wins over the
// minimum when the terminal cannot fit it.
func TestFitCellsNarrowAvailable(t *testing.T) {
	t.Parallel()

	cols, rows := FitCells(8, 8, 5, MaxThumbnailCols, MaxThumbnailRows, testCell)
	require.LessOrEqual(t, cols, 5)
	require.GreaterOrEqual(t, cols, 1)
	require.GreaterOrEqual(t, rows, 1)
}

// TestFitCellsUnknownCellSize verifies the conventional 1:2 cell is assumed
// when the terminal reported no pixel size.
func TestFitCellsUnknownCellSize(t *testing.T) {
	t.Parallel()

	cols, rows := FitCells(100, 100, 78, MaxThumbnailCols, MaxThumbnailRows, CellSize{})
	require.Equal(t, MaxThumbnailRows, rows)
	require.Equal(t, 24, cols, "square image under the default 8x16 cell gives 24x12")
	require.Equal(t, 2*rows, cols)
}

// TestFitCellsCustomBounds verifies the preview overlay can ask for bounds
// larger than the thumbnail caps without changing the formula.
func TestFitCellsCustomBounds(t *testing.T) {
	t.Parallel()

	cols, rows := FitCells(1000, 500, 200, 180, 40, testCell)
	// A 2:1 image at 180 cols would be 45 rows; the 40-row cap pulls the
	// width back to 160.
	require.Equal(t, 160, cols)
	require.Equal(t, 40, rows)
}

// TestFitCellsInvalidInput verifies degenerate input yields an empty box
// rather than a negative or panicking one.
func TestFitCellsInvalidInput(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ w, h, avail int }{
		{0, 10, 80},
		{10, 0, 80},
		{10, 10, 0},
	} {
		cols, rows := FitCells(tc.w, tc.h, tc.avail, MaxThumbnailCols, MaxThumbnailRows, testCell)
		require.Zero(t, cols)
		require.Zero(t, rows)
	}
}

// TestPixelSize verifies the header decode reports PNG dimensions and
// rejects garbage without panicking.
func TestPixelSize(t *testing.T) {
	t.Parallel()

	// 8x8 red PNG fixture.
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAEUlEQVR42mP4z8CAFTEMLQkAKP8/wc53yE8AAAAASUVORK5CYII="
	data, err := base64.StdEncoding.DecodeString(png)
	require.NoError(t, err)
	w, h, ok := PixelSize(data)
	require.True(t, ok)
	require.Equal(t, 8, w)
	require.Equal(t, 8, h)

	w, h, ok = PixelSize([]byte("not an image"))
	require.False(t, ok)
	require.Zero(t, w)
	require.Zero(t, h)
}
