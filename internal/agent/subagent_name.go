package agent

import (
	"math/rand/v2"
	"strings"
	"sync"

	"github.com/charmbracelet/crush/internal/toolmeta"
)

// subagentNamer cycles through one shuffle of the first names, so a name
// never repeats until every other one has been used.
type subagentNamer struct {
	once  sync.Once
	mu    sync.Mutex
	order []int
	next  int
}

// name puts the next first name in front of label: "date-impl" becomes
// something like "betty-date-impl".
func (n *subagentNamer) name(label string) string {
	label = strings.TrimSpace(label)
	if label == "" {
		return ""
	}
	n.once.Do(func() { n.order = rand.Perm(len(toolmeta.SubagentFirstNames)) })
	n.mu.Lock()
	first := toolmeta.SubagentFirstNames[n.order[n.next%len(n.order)]]
	n.next++
	n.mu.Unlock()
	return first.Key + "-" + label
}
