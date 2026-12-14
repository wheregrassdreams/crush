package fsext

import (
	"os"
	"time"
)

// transientRetryBudget bounds how long a transient failure is retried.
const transientRetryBudget = 2 * time.Second

// RetryTransient runs op with backoff until it succeeds, fails with a
// non-transient error, or transientRetryBudget is spent.
func RetryTransient(op func() error) error {
	var slept time.Duration
	delay := time.Millisecond
	for {
		err := op()
		if err == nil || !isTransientFileError(err) || slept >= transientRetryBudget {
			return err
		}
		time.Sleep(delay)
		slept += delay
		delay = min(delay*2, 50*time.Millisecond)
	}
}

// ReadFile is os.ReadFile, retried while Windows briefly locks the file
// (another writer's rename, antivirus, the search indexer). Read any file
// written with [WriteFileAtomic] through it.
func ReadFile(path string) ([]byte, error) {
	var data []byte
	err := RetryTransient(func() (err error) {
		data, err = os.ReadFile(path)
		return err
	})
	return data, err
}
