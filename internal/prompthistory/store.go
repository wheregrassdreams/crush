// Package prompthistory keeps the prompts a user recently typed in one
// newline-delimited JSON file. It replaces the database-backed history scan:
// prompt recall is a client-local feature, so it needs no schema, no service
// and no per-session round trip.
//
// The file is append-only until it grows past maxFileSize; a rewrite then
// keeps the newest maxRecords lines. Reading tolerates corrupt or partial
// lines, because a crash mid-write must never make history unusable.
package prompthistory

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultRecent is how many prompts the UI loads for recall.
	DefaultRecent = 200

	// maxRecords is the number of lines kept when the file is trimmed.
	maxRecords = 200
	// maxFileSize bounds the on-disk history. A rewrite keeps the newest
	// maxRecords lines once it is exceeded.
	maxFileSize = 256 << 10
	// tailSize is how much of the file is read to find the newest record.
	tailSize = 8 << 10
)

// record is one prompt as stored on disk.
type record struct {
	Time int64  `json:"t"`
	Text string `json:"text"`
}

// Store is a prompt history file. The zero value is unusable; call New. A nil
// *Store is safe and no-ops.
type Store struct {
	path string
	mu   sync.Mutex
}

// New returns a store backed by path. An empty path disables the store.
func New(path string) *Store {
	return &Store{path: path}
}

// Append records text as the newest prompt. A prompt identical to the newest
// record is skipped, so resubmitting a failed turn does not fill the history.
// The file is created with 0o600 permissions and its directory with 0o700.
func (s *Store) Append(ctx context.Context, text string) error {
	if s == nil || s.path == "" || strings.TrimSpace(text) == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	if newest, ok := s.newestLocked(); ok && newest == text {
		return nil
	}

	f, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	data, err := json.Marshal(record{Time: time.Now().UnixMilli(), Text: text})
	if err == nil {
		data = append(data, '\n')
		_, err = f.Write(data)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return s.trimLocked()
}

// Recent returns up to n prompts, newest first. Consecutive duplicates are
// collapsed. Corrupt lines are skipped; a missing file is not an error.
func (s *Store) Recent(ctx context.Context, n int) ([]string, error) {
	if s == nil || s.path == "" || n <= 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	return readRecent(f, n), nil
}

// newestLocked returns the text of the newest valid record. Callers hold mu.
func (s *Store) newestLocked() (string, bool) {
	f, err := os.Open(s.path)
	if err != nil {
		return "", false
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", false
	}
	start := max(0, info.Size()-tailSize)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", false
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return "", false
	}

	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	// When the read started mid-line, the first line is a partial record;
	// walking backwards avoids it naturally.
	for i := len(lines) - 1; i >= 0; i-- {
		if rec, ok := parseRecord(lines[i]); ok {
			return rec.Text, true
		}
	}
	return "", false
}

// trimLocked rewrites the file with the newest maxRecords lines once it
// exceeds maxFileSize. Callers hold mu.
func (s *Store) trimLocked() error {
	info, err := os.Stat(s.path)
	if err != nil || info.Size() <= maxFileSize {
		return nil
	}

	data, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	lines := nonEmptyLines(string(data))
	if len(lines) <= maxRecords {
		return nil
	}
	keep := lines[len(lines)-maxRecords:]

	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".prompt_history-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // No-op after a successful rename.

	if _, err := tmp.WriteString(strings.Join(keep, "\n") + "\n"); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path)
}

// readRecent decodes the records in f and returns the newest n texts.
func readRecent(f io.Reader, n int) []string {
	reader := bufio.NewReaderSize(f, 64<<10)

	var newest []string
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			if rec, ok := parseRecord(line); ok && strings.TrimSpace(rec.Text) != "" {
				// Records arrive oldest first; keep one slot per text and
				// reverse at the end so consecutive duplicates collapse in
				// time order.
				if len(newest) == 0 || newest[len(newest)-1] != rec.Text {
					newest = append(newest, rec.Text)
					if len(newest) > n {
						newest = newest[1:]
					}
				}
			}
		}
		if err != nil {
			// io.EOF, or a real read error: keep what we have.
			break
		}
	}

	for i, j := 0, len(newest)-1; i < j; i, j = i+1, j-1 {
		newest[i], newest[j] = newest[j], newest[i]
	}
	return newest
}

// parseRecord decodes one line, reporting false for corrupt entries.
func parseRecord(line string) (record, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return record{}, false
	}
	var rec record
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return record{}, false
	}
	return rec, true
}

// nonEmptyLines splits text into non-empty lines.
func nonEmptyLines(text string) []string {
	lines := strings.Split(text, "\n")
	out := lines[:0]
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}
