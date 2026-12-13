// Package toolmeta holds the tool names and the parameter, permission and
// response metadata types the frontend needs to render tool calls. They live
// here instead of in internal/agent/tools so the UI can decode tool payloads
// without importing the agent runtime.
//
// This is a mechanical carve: every type is copied verbatim, JSON tags
// included, and the runtime keeps aliases so its call sites are unchanged.
package toolmeta

// Tool names. These are the wire names the agent puts on tool calls and
// results; the UI switches on them to pick a renderer.
const (
	BashToolName         = "bash"
	JobOutputToolName    = "job_output"
	JobKillToolName      = "job_kill"
	ViewToolName         = "view"
	WriteToolName        = "write"
	EditToolName         = "edit"
	MultiEditToolName    = "multiedit"
	GlobToolName         = "glob"
	GrepToolName         = "grep"
	LSToolName           = "ls"
	DownloadToolName     = "download"
	FetchToolName        = "fetch"
	AgenticFetchToolName = "agentic_fetch"
	WebFetchToolName     = "web_fetch"
	WebSearchToolName    = "web_search"
	SourcegraphToolName  = "sourcegraph"
	TodosToolName        = "todos"
	QuestionToolName     = "question"

	// BashNoOutput is the result content the bash tool returns for a
	// command that printed nothing.
	BashNoOutput = "no output"
)

// Subagent tool names. They are runtime-only today (an external ACP agent
// owns its own tools), but the transcript renderer still recognises them.
const (
	AgentToolName         = "agent"
	AgentDispatchToolName = "agent_dispatch"
	AgentSendToolName     = "agent_send"
	AgentStatusToolName   = "agent_status"
	AgentStopToolName     = "agent_stop"
)
