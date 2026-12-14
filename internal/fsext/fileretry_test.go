package fsext

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRetryTransientRetriesUntilSuccess(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("transient")
	attempts := 0
	var sleeps []time.Duration
	err := retryTransient(func() error {
		attempts++
		if attempts < 3 {
			return wantErr
		}
		return nil
	}, func(err error) bool { return errors.Is(err, wantErr) }, time.Second, func(delay time.Duration) {
		sleeps = append(sleeps, delay)
	})
	require.NoError(t, err)
	require.Equal(t, 3, attempts)
	require.Equal(t, []time.Duration{time.Millisecond, 2 * time.Millisecond}, sleeps)
}

func TestRetryTransientStopsOnPermanentError(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("permanent")
	attempts := 0
	err := retryTransient(func() error {
		attempts++
		return wantErr
	}, func(error) bool { return false }, time.Second, func(time.Duration) {})
	require.ErrorIs(t, err, wantErr)
	require.Equal(t, 1, attempts)
}

func TestRetryTransientStopsAtBudget(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("transient")
	attempts := 0
	var slept time.Duration
	err := retryTransient(func() error {
		attempts++
		return wantErr
	}, func(err error) bool { return errors.Is(err, wantErr) }, 10*time.Millisecond, func(delay time.Duration) {
		slept += delay
	})
	require.ErrorIs(t, err, wantErr)
	require.Equal(t, 5, attempts, "delays 1, 2, 4, and 8 ms are tried before the budget is spent")
	require.Equal(t, 15*time.Millisecond, slept, "no further attempt runs once the slept time reaches the budget")
}

// TestRenameFileWithRetriesTransientFailure exercises the rename retry path
// itself with an injected sharing violation, so it runs on every platform.
func TestRenameFileWithRetriesTransientFailure(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("sharing violation")
	attempts := 0
	err := renameFileWith("snapshot.tmp", "snapshot.json", func(string, string) error {
		attempts++
		if attempts < 3 {
			return wantErr
		}
		return nil
	}, func(err error) bool { return errors.Is(err, wantErr) }, func(time.Duration) {})
	require.NoError(t, err)
	require.Equal(t, 3, attempts)
}
