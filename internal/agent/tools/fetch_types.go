package tools

import "github.com/charmbracelet/crush/internal/toolmeta"

const AgenticFetchToolName = toolmeta.AgenticFetchToolName

const WebFetchToolName = toolmeta.WebFetchToolName

const WebSearchToolName = toolmeta.WebSearchToolName

// LargeContentThreshold is the size threshold for saving content to a file.
const LargeContentThreshold = 50000 // 50KB

type AgenticFetchParams = toolmeta.AgenticFetchParams

type AgenticFetchPermissionsParams = toolmeta.AgenticFetchPermissionsParams

type WebFetchParams = toolmeta.WebFetchParams

type WebSearchParams = toolmeta.WebSearchParams

type FetchParams = toolmeta.FetchParams

type FetchPermissionsParams = toolmeta.FetchPermissionsParams
