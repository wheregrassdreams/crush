// Package toolmeta holds the tool names and the parameter, permission and
// response metadata types the frontend needs to render tool calls. They live
// here instead of in internal/agent/tools so the UI can decode tool payloads
// without importing the agent runtime.
//
// This is a mechanical carve of the tool wire contract the transcript
// renders; the types exist only here now that the agent runtime is gone.
package toolmeta

// Tool names. These are the wire names the agent puts on tool calls and
// results; the UI switches on them to pick a renderer.
const (
	BashToolName        = "bash"
	JobOutputToolName   = "job_output"
	JobKillToolName     = "job_kill"
	ViewToolName        = "view"
	WriteToolName       = "write"
	EditToolName        = "edit"
	MultiEditToolName   = "multiedit"
	GlobToolName        = "glob"
	GrepToolName        = "grep"
	LSToolName          = "ls"
	DownloadToolName    = "download"
	FetchToolName       = "fetch"
	WebFetchToolName    = "web_fetch"
	WebSearchToolName   = "web_search"
	SourcegraphToolName = "sourcegraph"
	TodosToolName       = "todos"
	// TodoWriteToolName is DSH's model-facing task-progress tool. It uses
	// the same native To-Do card and session todo state as the legacy
	// todos tool.
	TodoWriteToolName = "todo_write"
	QuestionToolName  = "question"
	// AskUserQuestionToolName is DSH's model-facing question tool. It uses
	// the same native question dialog and transcript card as the legacy
	// question tool, with DSH's tool-schema shapes.
	AskUserQuestionToolName = "ask_user_question"

	// BashNoOutput is the result content the bash tool returns for a
	// command that printed nothing.
	BashNoOutput = "no output"
)
