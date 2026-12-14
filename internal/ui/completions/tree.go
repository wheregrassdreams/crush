package completions

import (
	"slices"
	"strings"

	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/sahilm/fuzzy"
)

// completionView identifies which representation of the file candidates the
// popup is showing. Both views share the same list, selection, scroll offset,
// and pointer geometry; only the rows differ.
type completionView uint8

const (
	viewFuzzy completionView = iota
	viewTree
)

// treeNode is one directory or file in the project tree built from the
// completion candidates. The tree is derived from the already-loaded file
// list, so switching views never touches the filesystem or blocks the UI.
type treeNode struct {
	name      string
	path      string
	valuePath string
	isDir     bool
	children  []*treeNode
	index     map[string]*treeNode
}

// normalizeTreePath cleans a candidate path for hierarchy and identity
// comparisons without changing the path stored in a mention.
func normalizeTreePath(path string) string {
	path = strings.ReplaceAll(path, `\`, `/`)
	path = strings.TrimSuffix(path, "/")
	if path == "" {
		return ""
	}
	return path
}

// buildTree turns the flat completion paths into a sorted directory tree.
func buildTree(files []FileCompletionValue) *treeNode {
	root := &treeNode{isDir: true}
	for _, file := range files {
		raw := file.Path
		path := normalizeTreePath(raw)
		if path == "" {
			continue
		}
		isDir := file.IsDir || strings.HasSuffix(raw, "/") || strings.HasSuffix(raw, `\`)
		parts := strings.Split(path, "/")

		parent := root
		prefix := ""
		for i, part := range parts {
			if part == "" || part == "." {
				continue
			}
			if prefix == "" {
				prefix = part
			} else {
				prefix += "/" + part
			}
			child := parent.ensure(part, prefix)
			last := i == len(parts)-1
			if !last {
				child.isDir = true
				parent = child
				continue
			}
			if isDir {
				child.isDir = true
				if child.valuePath == "" {
					child.valuePath = raw
				}
			} else if !child.isDir {
				child.valuePath = raw
			} else if child.valuePath == "" {
				child.valuePath = raw
			}
		}
	}
	sortTree(root)
	return root
}

func (n *treeNode) ensure(name, path string) *treeNode {
	if n.index == nil {
		n.index = make(map[string]*treeNode)
	}
	if child, ok := n.index[name]; ok {
		return child
	}
	child := &treeNode{name: name, path: path}
	n.index[name] = child
	n.children = append(n.children, child)
	return child
}

func sortTree(n *treeNode) {
	slices.SortStableFunc(n.children, func(a, b *treeNode) int {
		if a.isDir != b.isDir {
			if a.isDir {
				return -1
			}
			return 1
		}
		if cmp := strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name)); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.name, b.name)
	})
	for _, child := range n.children {
		sortTree(child)
	}
}

// treeLabel renders one tree row: indentation by depth and a trailing slash
// for directories.
func treeLabel(n *treeNode, depth int) string {
	indent := strings.Repeat("  ", depth)
	if n.isDir {
		return indent + n.name + "/"
	}
	return indent + n.name
}

// buildTreeRows filters the project tree for query and flattens the visible
// rows. Matching paths come from the same fuzzy matcher the list view uses,
// so an entry selected in one view always exists in the other. Ancestors of
// matches are kept so the hierarchy stays intact.
func (c *Completions) buildTreeRows(query string) []list.FilterableItem {
	var matched map[string]bool
	if query != "" {
		matched = make(map[string]bool)
		for _, match := range fuzzy.FindFrom(query, list.FilterableItemsSource(c.allItems)) {
			if match.Index < 0 || match.Index >= len(c.allItems) {
				continue
			}
			if path := normalizeTreePath(c.allItems[match.Index].Filter()); path != "" {
				matched[path] = true
			}
		}
	}

	hasMatch := make(map[*treeNode]bool)
	var matchNode func(*treeNode) bool
	matchNode = func(n *treeNode) bool {
		if matched == nil {
			return true
		}
		if ok, seen := hasMatch[n]; seen {
			return ok
		}
		ok := matched[n.path]
		if !ok {
			for _, child := range n.children {
				if matchNode(child) {
					ok = true
					break
				}
			}
		}
		hasMatch[n] = ok
		return ok
	}

	rows := make([]list.FilterableItem, 0)
	var walk func(*treeNode, int)
	walk = func(parent *treeNode, depth int) {
		for _, child := range parent.children {
			if !matchNode(child) {
				continue
			}
			if child.isDir {
				rows = append(rows, c.newTreeItem(child, treeLabel(child, depth)))
				walk(child, depth+1)
				continue
			}
			rows = append(rows, c.newTreeItem(child, treeLabel(child, depth)))
		}
	}
	if c.treeRoot != nil {
		walk(c.treeRoot, 0)
	}
	return rows
}

func (c *Completions) newTreeItem(node *treeNode, label string) *CompletionItem {
	path := node.valuePath
	if path == "" {
		path = node.path
	}
	item := NewCompletionItem(
		label,
		FileCompletionValue{Path: path, IsDir: node.isDir},
		c.normalStyle,
		c.focusedStyle,
		c.hoverStyle,
		c.matchStyle,
	)
	return item
}

// showTree rebuilds the tree rows for the current query and keeps the
// selected entry at keepPath when it is still visible.
func (c *Completions) showTree(keepPath string) {
	c.filtered = c.buildTreeRows(c.query)
	c.list.SetItems(c.filtered...)
	// Tree rows are already filtered and carry their own display labels; keep
	// the filterable wrapper's fuzzy filter out of the tree path.
	c.list.SetFilter("")
	c.resize(false)
	c.selectPath(keepPath)
}

// showFuzzy rebuilds the fuzzy list for the current query and keeps the
// selected entry at keepPath when it still matches.
func (c *Completions) showFuzzy(keepPath string) {
	c.applyNamePriorityFilter(c.query)
	c.resize(false)
	c.selectPath(keepPath)
}

// toggleView swaps the fuzzy list and the project tree, preserving the query
// and the selected entry.
func (c *Completions) toggleView() {
	if !c.open {
		return
	}
	path := c.selectedPath()
	c.list.ClearHover()
	if c.view == viewTree {
		c.view = viewFuzzy
		c.list.SetReverse(true)
		c.showFuzzy(path)
		return
	}
	c.view = viewTree
	c.list.SetReverse(false)
	c.showTree(path)
}

// selectedPath returns the filesystem path of the selected row in the active
// view, or "" when nothing is selected.
func (c *Completions) selectedPath() string {
	idx := c.list.Selected()
	if idx < 0 || idx >= len(c.filtered) {
		return ""
	}
	if item, ok := c.filtered[idx].(*CompletionItem); ok {
		return completionPath(item)
	}
	return ""
}

// selectPath selects path in the active rows, falling back to the first
// descendant when the selected tree directory is not itself a list entry.
func (c *Completions) selectPath(path string) {
	if len(c.filtered) == 0 {
		c.list.SetSelected(-1)
		return
	}
	idx := -1
	if path != "" {
		for i, row := range c.filtered {
			item, ok := row.(*CompletionItem)
			if !ok {
				continue
			}
			if completionPath(item) == path {
				idx = i
				break
			}
		}
		if idx < 0 {
			norm := normalizeTreePath(path)
			for i, row := range c.filtered {
				item, ok := row.(*CompletionItem)
				if !ok {
					continue
				}
				if normalizeTreePath(completionPath(item)) == norm {
					idx = i
					break
				}
			}
		}
		if idx < 0 {
			prefix := normalizeTreePath(path) + "/"
			for i, row := range c.filtered {
				item, ok := row.(*CompletionItem)
				if !ok {
					continue
				}
				if strings.HasPrefix(normalizeTreePath(completionPath(item)), prefix) {
					idx = i
					break
				}
			}
		}
	}
	if idx < 0 {
		idx = 0
	}
	c.list.SetSelected(idx)
	c.list.ScrollToSelected()
}

func completionPath(item *CompletionItem) string {
	if value, ok := item.Value().(FileCompletionValue); ok {
		return value.Path
	}
	return ""
}
