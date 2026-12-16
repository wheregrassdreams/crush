// Package workspace defines the Workspace interface used by all frontends.
//
// This file adds a third implementation, ACPWorkspace, which runs the TUI
// against an external Agent Client Protocol agent instead of Crush's own
// agent runtime. The agent owns the conversation, the tools and the session
// store; this workspace only translates ACP traffic into the domain types
// the TUI already renders.
package workspace

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"

	acp "github.com/charmbracelet/crush/internal/acpclient"
	"github.com/charmbracelet/crush/internal/agents"
	"github.com/charmbracelet/crush/internal/bang"
	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/contextfiles"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/sessioncache"
)

// ErrACPUnsupported is returned by operations the external agent cannot
// provide, such as Crush's own compaction or LSP management.
var ErrACPUnsupported = errors.New("not supported by the connected ACP agent")

// Capabilities reports the optional ACP features the connected agent
// advertises during initialize. A feature the agent does not advertise must
// not be called: it would fail with a method-not-found error.
//
// Every bool is derived from Set, which carries the tri-state value, source,
// scope (name@version) and optional reason for each capability. Existing call
// sites keep using the bool fields; new code reads [ACPWorkspace.CapabilitySet]
// (or Set) so it can distinguish Unknown from Denied and report provenance.
type Capabilities struct {
	// Set is the provenance-carrying capability table these bools derive
	// from. It is nil/empty when a test builds Capabilities directly.
	Set capability.Set

	LoadSession bool
	// ResumeSession reports sessionCapabilities.resume: the agent can
	// reattach to an existing session but does not replay its transcript.
	// DSH advertises this instead of session/load.
	ResumeSession bool
	// Fork reports sessionCapabilities.fork: the agent can create a new
	// session from an existing one through the unstable session/fork
	// method. The method is unstable, so it is only called when advertised.
	Fork          bool
	ListSessions  bool
	DeleteSession bool
	// SystemPrompt reports whether the agent accepts a client-provided
	// system prompt on session/new. Sending one without this is a protocol
	// violation, so context files are dropped when it is false; agents that
	// load their own instructions (see agentManagesContextFiles) do not get
	// a dropped-context warning.
	SystemPrompt bool
	// PromptImages reports whether the agent accepts image content blocks
	// in session/prompt (agentCapabilities.promptCapabilities.image).
	// Without it image attachments fall back to @path text.
	PromptImages bool
	// Subagents reports whether subagent updates can be rendered. The
	// client advertises this capability during initialize; ACP has no
	// agent-side flag for it.
	Subagents bool
	// Queue reports whether the agent negotiated the _meta queue extension
	// (client declared it and the agent echoed it). When true, busy prompts
	// are submitted directly to the agent; otherwise the client queues them.
	Queue bool
	// Steer reports whether the agent negotiated the _meta steer extension.
	Steer bool
	// LiveStreaming reports whether the sideband connection negotiated the
	// ready live-streaming feature. It comes from the sideband capability
	// observation, never from the agent name.
	LiveStreaming bool
	// PermissionPresets reports whether the sideband connection negotiated
	// the ready permissions feature and subscribed to its channel.
	PermissionPresets bool
}

// promptCall is the session/prompt transport used by finishTurn and
// AgentSteer. It is nil in production and then falls back to the ACP client;
// tests set it to exercise queue and steer paths without subprocesses.
type promptCall func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error)

// activeTurn identifies one locally materialized turn in flight. assistantID
// follows a message split (text after tool activity) so update routing keeps
// targeting the turn's current assistant message.
type activeTurn struct {
	assistantID string
	// id is the deterministic turn identity item updates attach to.
	id string
	// prompt is the user prompt text for this turn, exposed as a native
	// queued prompt while it waits behind an earlier active turn.
	prompt string
	// cleared marks a native queued prompt the user removed from the queue
	// view; it is no longer reported as queued.
	cleared bool
}

// turnWatcher watches one in-flight session/prompt for idle stalls and for
// the grace period after an explicit cancel. It never fails a working turn:
// a stall only emits TurnStalled, while a cancel that the agent ignores
// force-retires the turn once the grace period expires.
type turnWatcher struct {
	// lastActivity is the UnixNano of the last agent update for the turn.
	lastActivity atomic.Int64
	// activity wakes the watcher when an update arrives.
	activity chan struct{}
	// cancelCh is closed once an explicit cancel is requested.
	cancelCh   chan struct{}
	cancelOnce sync.Once
	// forceRetire is closed when the cancel grace period expires.
	forceRetire chan struct{}
	// done is closed when the prompt returns normally or is force-retired.
	done chan struct{}
}

// pendingPermission is one in-flight session/request_permission call, held
// open until the TUI answers through PermissionSelectOption,
// PermissionGrant or PermissionDeny.
type pendingPermission struct {
	options    []acpsdk.PermissionOption
	result     chan permissionResolution
	approvalID string
}

// acpSessionIO is the slice of the ACP client that owns a session's
// lifecycle and listing. *acp.Client implements it; tests provide a fake so
// session paths can be exercised without spawning an agent.
type acpSessionIO interface {
	ListSessions(context.Context, acpsdk.ListSessionsRequest) (acpsdk.ListSessionsResponse, error)
	ResumeSession(context.Context, acpsdk.ResumeSessionRequest) (acpsdk.ResumeSessionResponse, error)
	ForkSession(context.Context, acpsdk.UnstableForkSessionRequest) (acpsdk.UnstableForkSessionResponse, error)
	LoadSessionReplay(context.Context, acpsdk.LoadSessionRequest) (acpsdk.LoadSessionResponse, []acpsdk.SessionUpdate, error)
	Subscribe(acpsdk.SessionId) (<-chan acpsdk.SessionUpdate, error)
	CloseSession(context.Context, acpsdk.CloseSessionRequest) error
	DeleteSession(context.Context, acpsdk.DeleteSessionRequest) (acpsdk.DeleteSessionResponse, error)
}

// permissionResolution is the answer to a pending request: the exact option
// to put on the wire, plus the binary decision used for notifications and
// for agents that advertised no options.
type permissionResolution struct {
	optionID acpsdk.PermissionOptionId
	allow    bool
}

// ACPWorkspace drives a TUI against an external ACP agent.
type ACPWorkspace struct {
	client *acp.Client
	// sessionIO handles session lifecycle calls. It is nil in production and
	// then falls back to the ACP client; tests set a fake.
	sessionIO acpSessionIO
	// configIO handles session creation and set_config_option for the
	// remembered-selection path. It is nil in production and then falls back
	// to the ACP client; tests set a fake.
	configIO acpConfigIO
	// selectionMu serializes the read-modify-write of options.acp_selections
	// and the one-time stale-selection notice dedupe so two quick user picks
	// cannot lose one another.
	selectionMu sync.Mutex
	// selectionStaleNotified records agent/option/value triples already
	// announced as stale, so a stale memory is noticed once instead of on
	// every session. Guarded by selectionMu.
	selectionStaleNotified map[string]bool
	// selectionWarnOnce keeps a broken agent from logging one line per
	// session for a remembered selection it cannot restore.
	selectionWarnOnce sync.Once
	store             *config.ConfigStore
	cfg               *config.Config
	cwd               string
	ctx               context.Context
	cancel            context.CancelFunc

	// caps holds the bool projection of capSet. It is derived once during
	// initialize, before the workspace is shared, and read-only afterwards.
	caps Capabilities
	// capSet is the provenance-carrying capability table. It is immutable
	// after initialize and safe to read without w.mu.
	capSet capability.Set
	// runtimeCaps overlays post-initialize observations, currently the
	// optional sideband handshake. capRuntimeMu guards it independently of
	// w.mu because capabilitySet is also called while w.mu is held.
	capRuntimeMu sync.RWMutex
	runtimeCaps  capability.Set
	// sessionCaps holds per-session observations layered over capSet (for
	// example systemPrompt accepted on session/new). Guarded by mu. Negative
	// observations here are runtime-only and never persisted.
	sessionCaps map[string]capability.Set
	// promptCall overrides the ACP client for session/prompt in tests.
	promptCall promptCall
	// cancelCall overrides the ACP client for session/cancel in tests.
	cancelCall func(context.Context, acpsdk.CancelNotification) error
	// setModeCall overrides the ACP client for session/set_mode in tests.
	setModeCall func(context.Context, acpsdk.SetSessionModeRequest) (acpsdk.SetSessionModeResponse, error)

	// bang runs the local `!` shell. It lives in the frontend: a bang
	// command never reaches the agent, sends no session/prompt and asks no
	// permission.
	bang *bang.Runner

	// promptWarnOnce keeps the "agent cannot take a system prompt" warning
	// to one line per workspace instead of one per session.
	promptWarnOnce sync.Once
	// resumeWarnOnce keeps the "open as new" warning to one line per
	// workspace when the agent can neither load nor resume a session.
	resumeWarnOnce sync.Once
	// imageWarnOnce and undecodableImageWarnOnce keep capability/image
	// downgrade notices to one event per condition instead of one per turn.
	imageWarnOnce            sync.Once
	imageUnsentWarnOnce      sync.Once
	undecodableImageWarnOnce sync.Once

	// agentName is the display name the agent reported during initialize.
	agentName string
	// agentInfo is the full identity and raw _meta captured from the
	// initialize response. It is written once during the handshake,
	// before the workspace is shared, and read-only afterwards.
	agentInfo AgentInfo
	// agentFlavor is the presentation flavor detected from the reported
	// name. It carries only presentation hints; capability values come
	// solely from the capability set.
	agentFlavor *agents.Flavor
	// agentExtensions holds the extension names the agent echoed in
	// _meta.crush.extensions and the client declared.
	agentExtensions []string
	// auth holds the authentication methods the agent advertised during
	// initialize. It is written once during the handshake and read-only
	// afterwards.
	auth []AuthMethod
	// mcpSupport holds the MCP transports the agent accepts. stdio is
	// mandatory in ACP; http and sse are capability-gated, so a server on
	// an unsupported transport is never sent.
	mcpSupport MCPTransportSupport

	mu          sync.Mutex
	options     map[string][]acpsdk.SessionConfigOption
	commands    map[string][]AgentCommand
	modes       map[string]string
	compactions map[string][]Compaction
	loaded      map[string]bool
	replay      map[string]bool
	lastStop    map[string]string
	sessions    map[string]session.Session
	order       []string
	messages    map[string][]message.Message
	// items holds the per-session turn-item fold result: one normalized set
	// that live turns and session/load replays both append to or patch. The
	// message slice above stays the persisted projection renderers consume.
	items map[string][]Item
	// itemSeq is the deterministic per-session append sequence used for
	// item Seq values and fallback IDs. turnSeq allocates deterministic
	// TurnIDs. replayTurnIDs records the turn opened by a replayed user
	// message. Guarded by mu.
	itemSeq       map[string]uint64
	turnSeq       map[string]uint64
	replayTurnIDs map[string]string
	// unknownLogged deduplicates the one-time debug log for unknown update
	// variants per session and variant. Guarded by mu.
	unknownLogged map[string]bool
	current       string
	// turnStartIDs holds, per session, the IDs of messages that begin a turn
	// (a real user prompt, not a local shell command). The cache persists
	// these boundaries instead of guessing them from roles on every reload.
	// Guarded by mu.
	turnStartIDs map[string]map[string]bool

	// cache keeps the rendered transcript on disk so session/resume can
	// restore it after a restart. It is nil when no data directory is
	// configured. cacheMu guards the dirty set, the warning-dedupe set, the
	// per-session write locks, and the read-only set; cacheFlushMu serializes
	// snapshotting and writing so an older snapshot can never win a race with
	// a newer one. A session listed in cacheReadOnly is owned by another
	// process: it can be read but never written.
	cache         *sessioncache.Store
	cacheMu       sync.Mutex
	cacheDirty    map[string]uint64
	cacheWarned   map[string]bool
	cacheLocks    map[string]func()
	cacheReadOnly map[string]bool
	cacheFlushMu  sync.Mutex
	cacheDone     chan struct{}
	// cacheSave overrides the snapshot write in tests; nil uses cache.Save.
	cacheSave func(sessionID string, msgs []message.Message) error
	busy      map[string]bool
	// turnWatchers tracks in-flight prompt watchers per session. Guarded by
	// mu. turnCancelPending remembers a cancel that arrived before the turn's
	// watcher was registered, so an immediately-cancelled turn is never lost.
	turnWatchers      map[string][]*turnWatcher
	turnCancelPending map[string]time.Time
	// queued holds client-held prompts submitted while a session was running
	// a turn. It is the fallback when the agent did not negotiate the queue
	// extension; a negotiated queue submits to the agent directly.
	queued map[string][]queuedPrompt
	// turnStarts serializes prompt admission per session so a busy prompt
	// cannot overtake the turn that is still being prepared.
	turnStarts map[string]*sync.Mutex
	// activeTurns tracks locally materialized turns in flight per session, in
	// submission order. The front entry receives streamed updates; native
	// queueing can have more than one in flight.
	activeTurns   map[string][]*activeTurn
	titleOverride map[string]string
	// acpSessionFields caches the fields reported by ACP session/list and
	// session_info_update so asynchronous sideband metadata refreshes cannot
	// demote fields ACP already reported. Guarded by mu.
	acpSessionFields map[string]acpSessionFields
	// hidden holds session IDs the user explicitly removed from the list.
	// Close-only agents keep the session on their side, so session/list would
	// otherwise bring the row back. Guarded by mu and persisted in the global
	// config; only DeleteSession adds to it.
	hidden map[string]bool
	// files holds the modified files reported by tool calls, per session.
	// It is in memory only: session/load replays no tool-call history, so a
	// resumed session starts empty instead of reconstructing one.
	files   map[string]map[string]modifiedFile
	fileSeq uint64
	// usage holds the last usage_update the agent reported for a session.
	// It is in memory only: a resumed session starts without usage until the
	// agent reports it again.
	usage map[string]SessionUsage
	// subagents holds the child sessions each parent announced. It is in
	// memory only: session/load replays no subagent history, so a resumed
	// session starts empty.
	subagents   map[string]map[string]Subagent
	subagentSeq uint64
	// sidebandSubagents holds sideband-reported child records keyed by child
	// session ID, and sidebandSubagentParents maps each parent session to the
	// children shown in its sidebar. sidebandSubagentGen invalidates in-flight
	// subagents.list refreshes. Guarded by mu.
	sidebandSubagents       map[string]*sidebandSubagentRecord
	sidebandSubagentParents map[string]map[string]bool
	sidebandSubagentGen     map[string]uint64
	// compactionACP marks compaction IDs owned by ACP so sideband updates for
	// the same ID are ignored (ACP stays authoritative). compactionSideband
	// records the IDs that came from the sideband so a disconnect can drop
	// them. compactionGen invalidates in-flight compaction.summary seeds.
	// Guarded by mu.
	compactionACP      map[string]map[string]bool
	compactionSideband map[string]map[string]bool
	compactionGen      map[string]uint64
	// loadLocks serializes session/load per session so two callers cannot
	// replay the same transcript at once.
	loadLocks map[string]*sync.Mutex

	permMu   sync.Mutex
	permMode permission.PermissionMode
	pending  map[string]*pendingPermission

	// permissionsMu guards the cached sideband permission preset catalog,
	// per-session effective state, and advisory approval metadata.
	permissionsMu          sync.Mutex
	permissionCatalog      PermissionPresetCatalog
	permissionStates       map[string]PermissionState
	approvalMetadataByCall map[string]ApprovalMetadata
	approvalMetadataByID   map[string]ApprovalMetadata
	permissionRefreshGen   uint64

	// permissionTimeout bounds how long a request may block the agent when
	// the modal is never answered.
	permissionTimeout time.Duration

	// elicitMu guards pendingElicitations, the in-flight elicitation/create
	// calls awaiting a TUI answer, decline or cancel.
	elicitMu            sync.Mutex
	pendingElicitations map[string]*pendingElicitation
	// elicitationTimeout bounds how long an elicitation may block the agent
	// when its form is never answered.
	elicitationTimeout time.Duration

	events chan tea.Msg
	msgSeq atomic.Uint64

	// agentExit records the first unexpected process exit. agentExitCh is
	// closed at the same time so in-flight turns wake and finalize with an
	// error instead of waiting on a dead agent. Guarded by mu.
	agentExit   *acp.ProcessExit
	agentExitCh chan struct{}

	// sideband is the optional live DSH streaming connection. It is
	// additive: ACP remains authoritative for sessions, tools, permissions
	// and committed message content.
	sideband sidebandRuntime
	// sidebandRequestTimeout overrides sideband.Options.RequestTimeout in
	// tests; zero uses the client default.
	sidebandRequestTimeout time.Duration
	// sideband job cache: owned jobs per session plus unowned jobs, kept in
	// first-seen order. jobTracked remembers sessions the UI has refreshed so
	// a reconnect can reload them; jobSeq orders display rows.
	jobsMu     sync.Mutex
	jobOwned   map[string]map[string]backgroundJobEntry
	jobUnowned map[string]backgroundJobEntry
	jobTracked map[string]bool
	jobSeq     uint64
	// sidebandQueue holds the cached native queue snapshot per session.
	// sidebandQueueTracked remembers sessions to refresh on reconnect, and
	// sidebandQueueGen invalidates stale in-flight queue.list results.
	sidebandQueueMu      sync.Mutex
	sidebandQueues       map[string]QueueSnapshot
	sidebandQueueTracked map[string]bool
	sidebandQueueGen     map[string]uint64

	// sideband goal cache keyed by session ID. goalsGen invalidates in-flight
	// goals.get refreshes; goalTracked remembers sessions to refresh on
	// connect/reconnect. Guarded by goalsMu.
	goalsMu      sync.Mutex
	goals        map[string]Goal
	goalObserved map[string]bool
	goalTracked  map[string]bool
	goalsGen     map[string]uint64
	// sidebandSessions holds live stream attempt state and drafts awaiting
	// reconciliation with ACP committed chunks, keyed by session ID.
	// Guarded by mu.
	sidebandSessions map[string]*sidebandSessionState
	// sidebandQuestionMu guards pendingSidebandQuestions, the in-flight DSH
	// userQuestions/request prompts awaiting a TUI answer or cancellation.
	sidebandQuestionMu       sync.Mutex
	pendingSidebandQuestions map[string]*pendingSidebandQuestion

	// sidebandCommandsMu guards the cached sideband-advertised command lists
	// and their refresh generations.
	sidebandCommandsMu       sync.Mutex
	sidebandCommands         map[string][]AgentCommand
	sidebandCommandsObserved map[string]bool
	sidebandCommandsGen      map[string]uint64

	// planMu guards the cached sideband DSH plan state per session and its
	// refresh generations.
	planMu     sync.Mutex
	planStates map[string]PlanModeState
	planGen    map[string]uint64

	// sidebandSessionMu guards per-session sideband transcript bookkeeping
	// used to decide whether a reconnect should attempt a snapshot refresh.
	sidebandSessionMu   sync.Mutex
	sidebandTranscripts map[string]sidebandTranscriptState
	// sidebandTodoSessions marks sessions whose current todos came from DSH
	// todo/write sideband events. Guarded by mu.
	sidebandTodoSessions map[string]bool
	// localUserPrompts records prompt text and the local message ID echoed
	// locally through ACP so live sideband user/message events for the same
	// prompts do not emit a duplicate transcript message and can record the
	// DSH message ID mapping. Guarded by mu.
	localUserPrompts map[string][]pendingLocalUserPrompt
	// userMessageIDMap maps session ID -> local message ID -> DSH
	// user/message event ID. Used to translate selected UI messages into
	// session-cut anchors when the stored ID was generated locally. Guarded
	// by mu.
	userMessageIDMap map[string]map[string]string
	// nativeUserMessageIDs tracks whether every stored user message in a
	// session carries the agent-native DSH ID, so the transcript cache can
	// declare whether its message IDs are safe cut anchors. Guarded by mu.
	nativeUserMessageIDs map[string]bool
	// cutChildren holds freshly returned sideband cut children whose
	// disposed notification is ignored until the child has loaded once.
	// Guarded by mu.
	cutChildren map[string]bool

	closeOnce sync.Once
}

// NewACPWorkspace starts the external agent and completes the ACP handshake.
// The returned workspace owns the subprocess: Shutdown stops it.
func NewACPWorkspace(ctx context.Context, agentPath string, args []string, store *config.ConfigStore) (*ACPWorkspace, error) {
	var cfg *config.Config
	cwd, _ := os.Getwd()
	if store != nil {
		cfg = store.Config()
		cwd = store.WorkingDir()
	}
	// The `!` shell keeps per-session cwd/env state under the data
	// directory. bang.New falls back to the user cache directory, then the
	// system temp directory, when it is empty.
	dataDir := ""
	if cfg != nil && cfg.Options != nil {
		dataDir = cfg.Options.DataDirectory
	}
	w := &ACPWorkspace{
		store:                  store,
		cfg:                    cfg,
		cwd:                    cwd,
		bang:                   bang.New(dataDir),
		options:                make(map[string][]acpsdk.SessionConfigOption),
		commands:               make(map[string][]AgentCommand),
		modes:                  make(map[string]string),
		compactions:            make(map[string][]Compaction),
		loaded:                 make(map[string]bool),
		replay:                 make(map[string]bool),
		lastStop:               make(map[string]string),
		sessions:               make(map[string]session.Session),
		messages:               make(map[string][]message.Message),
		busy:                   make(map[string]bool),
		queued:                 make(map[string][]queuedPrompt),
		titleOverride:          make(map[string]string),
		hidden:                 make(map[string]bool),
		files:                  make(map[string]map[string]modifiedFile),
		usage:                  make(map[string]SessionUsage),
		subagents:              make(map[string]map[string]Subagent),
		loadLocks:              make(map[string]*sync.Mutex),
		pending:                make(map[string]*pendingPermission),
		pendingElicitations:    make(map[string]*pendingElicitation),
		permissionStates:       make(map[string]PermissionState),
		approvalMetadataByCall: make(map[string]ApprovalMetadata),
		approvalMetadataByID:   make(map[string]ApprovalMetadata),
		events:                 make(chan tea.Msg, 512),
		agentExitCh:            make(chan struct{}),
		permissionTimeout:      permissionTimeoutFromEnv(),
		elicitationTimeout:     elicitationTimeoutFromEnv(),
	}
	if dataDir != "" {
		w.cache = sessioncache.New(dataDir)
		w.cacheDirty = make(map[string]uint64)
		w.cacheWarned = make(map[string]bool)
		w.cacheLocks = make(map[string]func())
		w.cacheReadOnly = make(map[string]bool)
	}
	w.ctx, w.cancel = context.WithCancel(ctx)
	if w.cache != nil {
		w.cacheDone = make(chan struct{})
		go w.runTranscriptCache()
	}
	if cfg != nil && cfg.Options != nil {
		for id, title := range cfg.Options.SessionTitles {
			if title = strings.TrimSpace(title); title != "" {
				w.titleOverride[id] = title
			}
		}
	}
	w.loadHiddenSessions(cfg)

	opts := []acp.ClientOption{
		acp.WithCWD(cwd),
		acp.WithPermissionHandler(w.handlePermission),
		acp.WithElicitationHandler(w.handleElicitation),
		acp.WithExitHandler(w.handleAgentExit),
	}
	if dataDir != "" {
		opts = append(opts, acp.WithStderrLog(filepath.Join(dataDir, "logs", "acp-agent-stderr.log")))
	}
	client, err := acp.NewClient(w.ctx, agentPath, args, opts...)
	if err != nil {
		w.cancel()
		return nil, fmt.Errorf("create ACP client: %w", err)
	}
	w.client = client
	if err := client.Launch(); err != nil {
		w.cancel()
		return nil, fmt.Errorf("start ACP agent: %w", err)
	}

	resp, err := client.Initialize(w.ctx, acpsdk.InitializeRequest{
		ProtocolVersion: acpsdk.ProtocolVersionNumber,
		ClientInfo: &acpsdk.Implementation{
			Name:    "crush",
			Version: "acp-frontend",
		},
		ClientCapabilities: clientCapabilities(),
	})
	if err != nil {
		w.cancel()
		return nil, fmt.Errorf("ACP initialize: %w", err)
	}
	w.agentName = ""
	w.agentInfo = AgentInfo{
		// Keep both _meta maps raw: the response-level one carries the
		// extension echo, the capability-level one lets the frontend
		// inspect anything an agent attaches to agentCapabilities.
		Meta:             cloneMeta(resp.Meta),
		CapabilitiesMeta: cloneMeta(resp.AgentCapabilities.Meta),
	}
	if resp.AgentInfo != nil {
		w.agentName = resp.AgentInfo.Name
		w.agentInfo.Name = resp.AgentInfo.Name
		if resp.AgentInfo.Title != nil {
			w.agentInfo.Title = *resp.AgentInfo.Title
		}
		w.agentInfo.Version = resp.AgentInfo.Version
	}
	metaJSON := agents.MetaJSON(w.agentInfo.Meta)
	// Capabilities come only from observations: the initialize response and
	// the extension echo. Identity (name, version, flavor) contributes only
	// the provenance scope, never a value.
	w.agentExtensions = agents.Extensions(metaJSON)
	w.capSet = capabilitySetFromInitialize(w.agentInfo, resp.AgentCapabilities, metaJSON)
	w.caps = capabilitiesFromSet(w.capSet)
	// Identity only selects presentation hints; it is never an input to
	// the capability set.
	w.agentFlavor = agents.Detect(resp.AgentInfo, metaJSON)
	w.auth = authMethodsFromACP(resp.AuthMethods)
	// A local model router (magpie) is wired in as a custom gateway: the
	// agent only advertises the "gateway" method when the client declares
	// support, and the endpoint travels in authenticate's _meta.
	w.maybeAuthenticateGateway(w.ctx)
	w.mcpSupport = MCPTransportSupport{
		Stdio: true,
		HTTP:  resp.AgentCapabilities.McpCapabilities.Http,
		SSE:   resp.AgentCapabilities.McpCapabilities.Sse,
	}

	// Sessions the agent already knows about become resumable entries. A
	// list failure at startup must not abort the workspace; the sessions
	// dialog retries and reports the error when the user opens it.
	_ = w.mergeAgentSessions(w.ctx)

	// The live sideband is optional and connects asynchronously so a missing
	// or slow sideband never delays the ACP handshake or Update loop.
	w.startSideband()

	return w, nil
}

// handleAgentExit records an unexpected agent process exit, wakes in-flight
// turns so they finalize with an error, and announces the exit to the UI.
func (w *ACPWorkspace) handleAgentExit(exit acp.ProcessExit) {
	if w.ctx != nil && w.ctx.Err() != nil {
		return // intentional shutdown
	}
	w.mu.Lock()
	if w.agentExit != nil {
		w.mu.Unlock()
		return
	}
	stored := exit
	w.agentExit = &stored
	if w.agentExitCh == nil {
		w.agentExitCh = make(chan struct{})
	}
	exitCh := w.agentExitCh
	w.mu.Unlock()

	slog.Error("ACP agent stopped",
		"error", stored.Error(), "exitCode", stored.ExitCode, "stderrTail", stored.StderrTail)
	// Announce the exit before waking in-flight turns so the persistent
	// notice is queued ahead of their error RunComplete events.
	w.cancelAllElicitations()
	w.emit(AgentExited{
		Err:        stored,
		StderrTail: append([]string(nil), stored.StderrTail...),
	})
	close(exitCh)
}

// agentExitErr returns the recorded agent exit, if any.
func (w *ACPWorkspace) agentExitErr() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.agentExit != nil {
		return *w.agentExit
	}
	return nil
}

// agentExitStderr returns a copy of the recorded stderr tail, if any.
func (w *ACPWorkspace) agentExitStderr() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.agentExit == nil || len(w.agentExit.StderrTail) == 0 {
		return nil
	}
	return append([]string(nil), w.agentExit.StderrTail...)
}

// agentExitChan returns the channel closed when the agent exits. It is
// created on demand for tests that construct ACPWorkspace directly.
func (w *ACPWorkspace) agentExitChan() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.agentExitCh == nil {
		w.agentExitCh = make(chan struct{})
	}
	return w.agentExitCh
}

// Capabilities returns the optional ACP features the agent advertised.
// Callers use it to hide affordances the agent cannot serve instead of
// calling a method that answers with method-not-found. The returned copy
// carries the provenance set for new code; existing callers keep reading the
// bool fields.
func (w *ACPWorkspace) Capabilities() Capabilities {
	set := w.capabilitySet()
	caps := capabilitiesFromSet(set)
	return caps
}

// sessionIOClient returns the session lifecycle transport, falling back to
// the real ACP client outside tests.
func (w *ACPWorkspace) sessionIOClient() acpSessionIO {
	if w.sessionIO != nil {
		return w.sessionIO
	}
	return w.client
}

// clientCapabilities returns what this frontend advertises during
// initialize. ACP defines no client-side prompt capabilities: the agent
// advertises what it accepts (agentCapabilities.promptCapabilities.image) and
// this frontend follows it, so there is nothing to declare for images here.
//
// Declaring boolean config-option support lets the agent send on/off options;
// terminal auth stays off because this frontend cannot relaunch the agent in
// an interactive terminal. Subagents is an object even though it currently has
// no fields: omitting it means "this client cannot render child sessions", and
// a compliant agent then sends no subagent_update at all. Compaction is an
// object for the same reason: only a client that advertises it can receive
// ID-addressed compaction updates and summary chunks.
func clientCapabilities() acpsdk.ClientCapabilities {
	return acpsdk.ClientCapabilities{
		// Declare the client's extensions in the "crush" _meta namespace.
		// The agent opts in by echoing the names it supports; nothing is
		// assumed from its name.
		Meta: agents.ClientMeta(),
		Session: &acpsdk.ClientSessionCapabilities{
			// Agent-initiated compaction is reported as ID-addressed
			// updates. The empty object advertises the complete contract.
			Compaction: &acpsdk.CompactionCapabilities{},
			ConfigOptions: &acpsdk.SessionConfigOptionsCapabilities{
				Boolean: &acpsdk.BooleanConfigOptionCapabilities{},
			},
		},
		Auth: acpsdk.AuthCapabilities{
			Terminal: false,
			// Advertise the custom-gateway extension so an agent that can
			// route through an OpenAI-compatible endpoint offers it.
			Meta: acpsdk.Meta{"gateway": json.RawMessage("true")},
		},
		// Advertise both elicitation modes: the workspace installs a
		// handler and renders forms/URLs through the question UI.
		Elicitation: &acpsdk.ElicitationCapabilities{
			Form: &acpsdk.ElicitationFormCapabilities{},
			Url:  &acpsdk.ElicitationUrlCapabilities{},
		},
		Subagents: &acpsdk.SubagentCapabilities{},
	}
}

// maybeAuthenticateGateway authenticates through CRUSH_ACP_GATEWAY when the
// agent offers its gateway method. A local router needs no real credential,
// so the key defaults to a placeholder.
func (w *ACPWorkspace) maybeAuthenticateGateway(ctx context.Context) {
	baseURL := strings.TrimSpace(os.Getenv("CRUSH_ACP_GATEWAY"))
	if baseURL == "" {
		return
	}
	offered := false
	for _, method := range w.auth {
		if method.ID == "gateway" {
			offered = true
			break
		}
	}
	if !offered {
		return
	}
	key := strings.TrimSpace(os.Getenv("CRUSH_ACP_GATEWAY_KEY"))
	if key == "" {
		key = "dummy"
	}
	payload, err := json.Marshal(map[string]any{
		"baseUrl": baseURL,
		"headers": map[string]string{"Authorization": "Bearer " + key},
	})
	if err != nil {
		return
	}
	if _, err := w.client.Authenticate(ctx, acpsdk.AuthenticateRequest{
		MethodId: "gateway",
		Meta:     acpsdk.Meta{"gateway": json.RawMessage(payload)},
	}); err != nil {
		slog.Warn("ACP gateway authentication failed", "error", err, "baseUrl", baseURL)
		w.emitWarning("", "Gateway authentication failed: "+sanitizeTurnError(err)+". Later turns may fail until it is fixed.", true)
		return
	}
	slog.Info("ACP gateway authentication succeeded", "baseUrl", baseURL)
}

// emit queues an event for the TUI. It never blocks: a stalled UI must not
// stall the agent.
func (w *ACPWorkspace) emit(msg tea.Msg) {
	select {
	case w.events <- msg:
	default:
	}
}

// emitWarning queues a user-facing warning for the UI. Session warnings are
// surfaced through the same status/notice paths as cache and config notices.
func (w *ACPWorkspace) emitWarning(sessionID, message string, notice bool) {
	if strings.TrimSpace(message) == "" {
		return
	}
	w.emit(SessionWarning{
		SessionID: sessionID,
		Message:   message,
		Notice:    notice,
	})
}

func (w *ACPWorkspace) nextID(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), w.msgSeq.Add(1))
}

// --- Sessions ---

// acpSessionFields are the metadata fields ACP session/list or
// session_info_update reported for one session.
type acpSessionFields struct {
	title     string
	hasTitle  bool
	cwd       string
	updatedAt int64
	createdAt int64
}

// addSessionOrderLocked appends id to the unique session order when absent.
// Callers must hold w.mu.
func (w *ACPWorkspace) addSessionOrderLocked(id string) {
	if id == "" || slices.Contains(w.order, id) {
		return
	}
	w.order = append(w.order, id)
}

// removeSessionOrderLocked removes every occurrence of id from the session
// order. Callers must hold w.mu.
func (w *ACPWorkspace) removeSessionOrderLocked(id string) {
	if id == "" {
		return
	}
	w.order = slices.DeleteFunc(w.order, func(existing string) bool {
		return existing == id
	})
}

// CreateSession asks the agent for a new session, handing it the project and
// user context files as an append-only system prompt when the agent accepts
// one. A freshly created session is never hidden; an agent that reuses a
// previously hidden ID makes that ID visible again.
func (w *ACPWorkspace) CreateSession(ctx context.Context, title string) (session.Session, error) {
	servers, warnings, err := w.mcpServers()
	if err != nil {
		return session.Session{}, fmt.Errorf("mcp servers: %w", err)
	}
	w.logMCPWarnings(warnings)
	req := acpsdk.NewSessionRequest{
		Cwd:        w.cwd,
		McpServers: servers,
	}
	// Context files are re-read on every session creation so edits to
	// AGENTS.md and friends are picked up without a restart.
	systemPrompt, systemPromptSent := w.buildSystemPrompt("")
	req.SystemPrompt = systemPrompt
	client := w.configOptionClient()
	if client == nil {
		return session.Session{}, errors.New("ACP client is not running")
	}
	resp, err := client.NewSession(ctx, req)
	if err != nil {
		return session.Session{}, err
	}
	id := string(resp.SessionId)
	w.unhideSession(id)
	now := time.Now().Unix()
	sess := session.Session{
		ID:        id,
		Title:     title,
		Cwd:       w.cwd,
		CreatedAt: now,
		UpdatedAt: now,
	}
	w.mu.Lock()
	delete(w.compactions, id)
	delete(w.acpSessionFields, id)
	w.sessions[id] = sess
	w.addSessionOrderLocked(id)
	w.messages[id] = nil
	delete(w.turnStartIDs, id)
	w.resetItemStateLocked(id)
	w.loaded[id] = true
	w.replay[id] = false
	if w.sessionCaps == nil {
		w.sessionCaps = make(map[string]capability.Set)
	}
	w.sessionCaps[id] = w.recordSessionCapabilities(id, systemPromptSent)
	w.mu.Unlock()
	// Take the transcript write lock before any update can arrive. A brand
	// new ID is never contended in practice, but going through the same path
	// keeps the ownership rules uniform.
	w.ensureCacheWritable(id)
	w.applyConfigOptions(id, resp.ConfigOptions)
	// Restore the user's last picks before this session can take a prompt.
	// The call is bounded, never persists, and ignores failures, so a stale
	// memory cannot fail session/new.
	w.applyRememberedSelections(ctx, id, resp.ConfigOptions)
	if resp.Modes != nil {
		w.mu.Lock()
		w.modes[id] = string(resp.Modes.CurrentModeId)
		w.mu.Unlock()
	}
	go w.pump(id)
	w.emit(pubsub.Event[session.Session]{Type: pubsub.CreatedEvent, Payload: sess})
	w.emitMCPWarnings(id, warnings)
	w.requestSidebandCommandsRefresh(id)
	w.requestSidebandGoalRefresh(id)
	w.requestSidebandSubagentsRefresh(id)
	w.requestSidebandCompactionRefresh(id)
	w.requestSidebandQueueRefresh(id)
	return sess, nil
}

// GetSession returns a session by ID. Resuming a session that was previously
// hidden makes it visible in ListSessions again.
func (w *ACPWorkspace) GetSession(ctx context.Context, sessionID string) (session.Session, error) {
	w.unhideSession(sessionID)
	w.mu.Lock()
	sess, ok := w.sessions[sessionID]
	w.mu.Unlock()
	if !ok {
		w.mergeAgentSessions(ctx)
		w.mu.Lock()
		sess, ok = w.sessions[sessionID]
		w.mu.Unlock()
	}
	if !ok {
		return session.Session{}, fmt.Errorf("session %s not found", sessionID)
	}
	if err := w.ensureLoaded(ctx, sessionID); err != nil {
		return session.Session{}, err
	}
	w.confirmCutChild(sessionID)
	// The replay may carry session_info_update, so read the session again
	// instead of returning the pre-load snapshot.
	w.mu.Lock()
	sess = w.sessions[sessionID]
	w.mu.Unlock()
	return sess, nil
}

// ListSessions returns the sessions the UI can switch to, most recently
// updated first so --continue resumes the newest one. Hidden sessions are
// always skipped, even if the agent still lists them.
func (w *ACPWorkspace) ListSessions(ctx context.Context) ([]session.Session, error) {
	// Sideband metadata is cached by the attach/background refresh and kept
	// fresh by notifications. Never block the list on a sideband RPC: the
	// cache is folded with ACP session/list, which stays authoritative for
	// every field it reports, and explicit local renames still win.
	w.requestSidebandSessionsRefresh()
	listErr := w.mergeAgentSessions(ctx)
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]session.Session, 0, len(w.order))
	seen := make(map[string]bool, len(w.order))
	for _, id := range w.order {
		if id == "" || seen[id] || w.isHiddenLocked(id) {
			continue
		}
		seen[id] = true
		if sess, ok := w.sessions[id]; ok {
			if override := strings.TrimSpace(w.titleOverride[id]); override != "" {
				sess.Title = override
				w.sessions[id] = sess
			}
			out = append(out, sess)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	if listErr != nil {
		return out, listErr
	}
	return out, nil
}

// SaveSession persists a session title. When the sideband sessions feature is
// available and the title changed, the rename goes through sessions.rename and
// the returned metadata is applied; a failure leaves local state untouched and
// is returned to the caller as a user-visible error. Without the sideband the
// existing local title override persistence remains the fallback.
func (w *ACPWorkspace) SaveSession(ctx context.Context, sess session.Session) (session.Session, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	w.mu.Lock()
	current, known := w.sessions[sess.ID]
	w.mu.Unlock()
	titleChanged := !known || strings.TrimSpace(sess.Title) != strings.TrimSpace(current.Title)
	if titleChanged && strings.TrimSpace(sess.Title) != "" {
		if client := w.sidebandSessionClient(); client != nil {
			return w.renameSessionViaSideband(ctx, client, sess, sess.Title)
		}
	}
	return w.saveSessionLocally(sess), nil
}

// saveSessionLocally implements the local title persistence fallback used
// when the sideband is absent or unavailable.
func (w *ACPWorkspace) saveSessionLocally(sess session.Session) session.Session {
	sess.UpdatedAt = time.Now().Unix()
	w.mu.Lock()
	w.sessions[sess.ID] = sess
	w.addSessionOrderLocked(sess.ID)
	// A local rename wins over the title the agent reports later.
	if title := strings.TrimSpace(sess.Title); title != "" {
		if w.titleOverride == nil {
			w.titleOverride = make(map[string]string)
		}
		w.titleOverride[sess.ID] = title
	} else if w.titleOverride != nil {
		delete(w.titleOverride, sess.ID)
	}
	titles := w.sessionTitlesLocked()
	w.mu.Unlock()
	w.persistSessionTitles(titles)
	return sess
}

// rememberPromptTitle names a session from its first prompt. ACP has no
// rename and DSH returns no title at all, so without this every session in
// the picker is a hash. A title the user already set always wins.
func (w *ACPWorkspace) rememberPromptTitle(sessionID, prompt string) {
	w.mu.Lock()
	sess, ok := w.sessions[sessionID]
	if !ok || strings.TrimSpace(sess.Title) != "" || w.titleOverride[sessionID] != "" {
		w.mu.Unlock()
		return
	}
	title := sessionTitleFromPrompt(prompt)
	if title == "" {
		w.mu.Unlock()
		return
	}
	sess.Title = title
	w.sessions[sessionID] = sess
	if w.titleOverride == nil {
		w.titleOverride = make(map[string]string)
	}
	w.titleOverride[sessionID] = title
	titles := w.sessionTitlesLocked()
	w.mu.Unlock()

	w.persistSessionTitles(titles)
	w.emit(pubsub.Event[session.Session]{Type: pubsub.UpdatedEvent, Payload: sess})
}

// sessionTitlesLocked copies the non-empty local titles for persistence.
// Callers must hold w.mu.
func (w *ACPWorkspace) sessionTitlesLocked() map[string]string {
	out := make(map[string]string, len(w.titleOverride))
	for id, title := range w.titleOverride {
		if title = strings.TrimSpace(title); title != "" {
			out[id] = title
		}
	}
	return out
}

// persistSessionTitles stores local display names in the global client
// config. It runs off the update loop; a failure only loses a display name.
func (w *ACPWorkspace) persistSessionTitles(titles map[string]string) {
	if w.store == nil {
		return
	}
	if err := w.store.SetConfigField(config.ScopeGlobal, "options.session_titles", titles); err != nil {
		slog.Warn("ACP: could not persist local session titles", "error", err)
		w.emitWarning("", "Could not save session titles; they may be lost after restart.", false)
	}
}

// loadHiddenSessions seeds the hidden set from the global client config.
func (w *ACPWorkspace) loadHiddenSessions(cfg *config.Config) {
	if cfg == nil || cfg.Options == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hidden == nil {
		w.hidden = make(map[string]bool)
	}
	for _, id := range cfg.Options.SessionHidden {
		if id = strings.TrimSpace(id); id != "" {
			w.hidden[id] = true
		}
	}
}

// isHiddenLocked reports whether a session ID is hidden. Callers must hold
// w.mu.
func (w *ACPWorkspace) isHiddenLocked(sessionID string) bool {
	return w.hidden != nil && w.hidden[sessionID]
}

// hiddenSessionIDsLocked copies the hidden set as a sorted slice for
// persistence. Callers must hold w.mu.
func (w *ACPWorkspace) hiddenSessionIDsLocked() []string {
	out := make([]string, 0, len(w.hidden))
	for id, hidden := range w.hidden {
		if hidden {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// persistHiddenSessions stores the local hidden session set in the global
// client config.
func (w *ACPWorkspace) persistHiddenSessions(ids []string) {
	if w.store == nil {
		return
	}
	if err := w.store.SetConfigField(config.ScopeGlobal, "options.session_hidden", ids); err != nil {
		slog.Warn("ACP: could not persist hidden sessions", "error", err)
		w.emitWarning("", "Could not save hidden sessions; deleted sessions may reappear after restart.", false)
	}
}

// unhideSession makes a hidden session visible again when it is explicitly
// created or resumed. It reports whether the hidden set changed.
func (w *ACPWorkspace) unhideSession(sessionID string) bool {
	w.mu.Lock()
	if !w.isHiddenLocked(sessionID) {
		w.mu.Unlock()
		return false
	}
	delete(w.hidden, sessionID)
	hidden := w.hiddenSessionIDsLocked()
	w.mu.Unlock()
	w.persistHiddenSessions(hidden)
	return true
}

// sessionTitleFromPrompt turns the first line of a prompt into a compact
// display title.
func sessionTitleFromPrompt(prompt string) string {
	for line := range strings.SplitSeq(prompt, "\n") {
		title := strings.Join(strings.Fields(line), " ")
		if title == "" {
			continue
		}
		const maxTitleRunes = 60
		runes := []rune(title)
		if len(runes) > maxTitleRunes {
			return strings.TrimSpace(string(runes[:maxTitleRunes-1])) + "…"
		}
		return title
	}
	return ""
}

// DeleteSession closes the agent-side session, sends session/delete when the
// agent advertises it, hides the ID locally, and forgets it. Close-only agents
// keep the session, so the local hidden set is what stops session/list from
// bringing the row back. Hidden IDs remain hidden until the session is
// explicitly created/resumed again or the user clears options.session_hidden.
func (w *ACPWorkspace) DeleteSession(ctx context.Context, sessionID string) error {
	var closeErr, deleteErr error
	if io := w.sessionIOClient(); io != nil {
		if err := io.CloseSession(ctx, acpsdk.CloseSessionRequest{SessionId: acpsdk.SessionId(sessionID)}); err != nil {
			closeErr = err
			slog.Debug("ACP close session failed", "error", err, "sessionId", sessionID)
		}
		if w.caps.DeleteSession {
			if _, err := io.DeleteSession(ctx, acpsdk.DeleteSessionRequest{SessionId: acpsdk.SessionId(sessionID)}); err != nil {
				deleteErr = err
				slog.Warn("ACP delete session failed", "error", err, "sessionId", sessionID)
			}
		}
	}
	w.mu.Lock()
	if w.hidden == nil {
		w.hidden = make(map[string]bool)
	}
	w.hidden[sessionID] = true
	delete(w.sessions, sessionID)
	delete(w.messages, sessionID)
	delete(w.turnStartIDs, sessionID)
	delete(w.items, sessionID)
	delete(w.itemSeq, sessionID)
	delete(w.turnSeq, sessionID)
	delete(w.replayTurnIDs, sessionID)
	delete(w.loaded, sessionID)
	delete(w.replay, sessionID)
	delete(w.busy, sessionID)
	delete(w.queued, sessionID)
	delete(w.options, sessionID)
	delete(w.commands, sessionID)
	delete(w.modes, sessionID)
	delete(w.compactions, sessionID)
	delete(w.lastStop, sessionID)
	delete(w.titleOverride, sessionID)
	delete(w.acpSessionFields, sessionID)
	delete(w.files, sessionID)
	delete(w.usage, sessionID)
	delete(w.subagents, sessionID)
	delete(w.sessionCaps, sessionID)
	delete(w.activeTurns, sessionID)
	delete(w.loadLocks, sessionID)
	delete(w.sidebandSessions, sessionID)
	delete(w.cutChildren, sessionID)
	delete(w.userMessageIDMap, sessionID)
	delete(w.localUserPrompts, sessionID)
	delete(w.nativeUserMessageIDs, sessionID)
	resetCompactionSourcesLocked(w, sessionID)
	w.removeSessionOrderLocked(sessionID)
	titles := w.sessionTitlesLocked()
	hidden := w.hiddenSessionIDsLocked()
	w.mu.Unlock()
	w.persistSessionTitles(titles)
	w.persistHiddenSessions(hidden)
	w.deleteCachedTranscript(sessionID)
	w.cancelSidebandQuestionsForSession(sessionID, "session closed")
	w.forgetSidebandCommands(sessionID)
	w.forgetSidebandJobs(sessionID)
	w.forgetSidebandQueue(sessionID)
	w.forgetSidebandGoals(sessionID)
	w.forgetSidebandSubagents(sessionID)
	w.forgetSidebandCompaction(sessionID)
	w.forgetSidebandPlan(sessionID)
	w.forgetSidebandSession(sessionID)
	w.emit(pubsub.Event[session.Session]{Type: pubsub.DeletedEvent, Payload: session.Session{ID: sessionID}})
	switch {
	case deleteErr != nil:
		w.emitWarning("", "Session is hidden locally, but the agent could not delete it: "+
			sanitizeTurnError(deleteErr)+". It may reappear in the session list.", false)
	case closeErr != nil:
		w.emitWarning("", "Session is hidden locally, but the agent could not close it: "+
			sanitizeTurnError(closeErr)+".", false)
	}
	return nil
}

// CreateAgentToolSessionID builds a child-session ID for an agent tool call.
func (w *ACPWorkspace) CreateAgentToolSessionID(messageID, toolCallID string) string {
	return "acp-tool:" + messageID + ":" + toolCallID
}

// ParseAgentToolSessionID reverses CreateAgentToolSessionID.
func (w *ACPWorkspace) ParseAgentToolSessionID(sessionID string) (string, string, bool) {
	rest, ok := strings.CutPrefix(sessionID, "acp-tool:")
	if !ok {
		return "", "", false
	}
	messageID, toolCallID, ok := strings.Cut(rest, ":")
	return messageID, toolCallID, ok
}

// SetCurrentSession records which session the UI is viewing.
func (w *ACPWorkspace) SetCurrentSession(_ context.Context, sessionID string) error {
	w.mu.Lock()
	w.current = sessionID
	w.mu.Unlock()
	w.requestSidebandCommandsRefresh(sessionID)
	w.requestSidebandGoalRefresh(sessionID)
	w.requestSidebandSubagentsRefresh(sessionID)
	w.requestSidebandCompactionRefresh(sessionID)
	w.requestSidebandQueueRefresh(sessionID)
	w.requestSidebandPlanRefresh(sessionID)
	w.requestPermissionStateRefresh(sessionID)
	return nil
}

// --- Messages ---

// ListMessages returns the messages accumulated for a session.
func (w *ACPWorkspace) ListMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	if err := w.ensureLoaded(ctx, sessionID); err != nil {
		return nil, err
	}
	w.confirmCutChild(sessionID)
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]message.Message(nil), w.messages[sessionID]...), nil
}

// ListUserMessages returns only user messages.
func (w *ACPWorkspace) ListUserMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	msgs, err := w.ListMessages(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	out := msgs[:0]
	for _, m := range msgs {
		if m.Role == message.User {
			out = append(out, m)
		}
	}
	return out, nil
}

// ListAllUserMessages returns user messages across every session.
func (w *ACPWorkspace) ListAllUserMessages(ctx context.Context) ([]message.Message, error) {
	sessions, err := w.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	var out []message.Message
	for _, sess := range sessions {
		msgs, err := w.ListUserMessages(ctx, sess.ID)
		if err != nil {
			continue
		}
		out = append(out, msgs...)
	}
	return out, nil
}

// RoutesChannelEvents reports that this workspace injects channel messages
// itself, so frontends must not.
func (w *ACPWorkspace) RoutesChannelEvents() bool { return true }

// --- Agent ---

// AgentRun sends a prompt to the agent and streams its updates back.
func (w *ACPWorkspace) AgentRun(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) error {
	return w.run(ctx, sessionID, prompt, attachments)
}

// AgentRunChannel runs a prompt that arrived on an MCP channel.
func (w *ACPWorkspace) AgentRunChannel(ctx context.Context, _ string, sessionID, prompt string, attachments ...message.Attachment) error {
	return w.run(ctx, sessionID, prompt, attachments)
}

// promptPayload is a prompt translated into ACP content blocks plus the
// parts of the locally echoed user message.
type promptPayload struct {
	// Text is the prompt text block, including @path fallbacks.
	Text string
	// Parts are the parts of the user message rendered by the frontend:
	// the text first, then one BinaryContent part per sent image.
	Parts []message.ContentPart
	// Blocks are the session/prompt content blocks.
	Blocks []acpsdk.ContentBlock
	// ImageFallbacks counts image attachments that were sent as @path
	// text because the agent does not accept image blocks.
	ImageFallbacks int
	// ImageUnsent counts image attachments that could not be represented
	// at all because the agent does not accept image blocks and the
	// attachment has no local file path for the @path fallback.
	ImageUnsent int
}

// buildPromptPayload translates a prompt and its attachments into ACP
// content blocks according to the resolved prompt-images strategy. Image
// attachments become base64 ImageBlock blocks when the strategy is
// StrategyPromptImages; otherwise they keep the text @path fallback so an
// agent with file access can still open them. Inline file/audio tokens stay
// in the prompt as readable references while their real @path lines are
// appended, and [Pasted text ...] tokens are expanded inline instead of
// emitting a dangling virtual paste path.
func buildPromptPayload(prompt string, attachments []message.Attachment, strategy Strategy) promptPayload {
	text := prompt
	var imageBlocks []acpsdk.ContentBlock
	var imageParts []message.ContentPart
	fallbacks := 0
	unsent := 0
	imagesSupported := strategy.Kind == StrategyPromptImages
	var fallbackImages []string
	pasted, others := splitPastedTextAttachments(attachments)

	for _, att := range others {
		if att.IsImage() && imagesSupported && len(att.Content) > 0 {
			imageBlocks = append(imageBlocks, acpsdk.ImageBlock(
				base64.StdEncoding.EncodeToString(att.Content),
				att.MimeType,
			))
			imageParts = append(imageParts, message.BinaryContent{
				Path:     att.FileName,
				MIMEType: att.MimeType,
				Data:     att.Content,
			})
			continue
		}
		if att.IsImage() {
			// Remember every image's fallback in attachment order so
			// inline [Image #N] tokens can be replaced at their authored
			// positions below.
			fallbackImages = append(fallbackImages, att.FilePath)
			if att.FilePath != "" {
				fallbacks++
			} else {
				unsent++
			}
			if imagesSupported && att.FilePath != "" {
				text += "\n\n@" + att.FilePath
			}
			continue
		}
		if att.FilePath != "" {
			text += "\n\n@" + att.FilePath
		}
	}

	if !imagesSupported && len(fallbackImages) > 0 {
		// Replace inline tokens with @path fallbacks in authored order,
		// then append any images that had no inline token at the end.
		replacedPrompt, inline := replacePromptImageTokens(text, fallbackImages)
		text = replacedPrompt
		for i := inline; i < len(fallbackImages); i++ {
			if fallbackImages[i] != "" {
				text += "\n\n@" + fallbackImages[i]
			}
		}
	}
	text = expandPromptPastedTextTokens(text, pasted)

	parts := make([]message.ContentPart, 0, 1+len(imageParts))
	parts = append(parts, message.TextContent{Text: text})
	parts = append(parts, imageParts...)

	blocks := make([]acpsdk.ContentBlock, 0, 1+len(imageBlocks))
	blocks = append(blocks, acpsdk.TextBlock(text))
	blocks = append(blocks, imageBlocks...)

	return promptPayload{
		Text:           text,
		Parts:          parts,
		Blocks:         blocks,
		ImageFallbacks: fallbacks,
		ImageUnsent:    unsent,
	}
}

// turn is one prompt turn that has already echoed its user message and
// created the assistant message the agent streams into.
type turn struct {
	payload   promptPayload
	assistant message.Message
	active    *activeTurn
}

// turnStartLock returns the per-session mutex that serializes prompt
// admission, so a prompt arriving while the first turn is still loading
// cannot be admitted out of order.
func (w *ACPWorkspace) turnStartLock(sessionID string) *sync.Mutex {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.turnStarts == nil {
		w.turnStarts = make(map[string]*sync.Mutex)
	}
	lock := w.turnStarts[sessionID]
	if lock == nil {
		lock = &sync.Mutex{}
		w.turnStarts[sessionID] = lock
	}
	return lock
}

func (w *ACPWorkspace) run(ctx context.Context, sessionID, prompt string, attachments []message.Attachment) error {
	if err := w.AgentReadyErr(); err != nil {
		return err
	}
	start := w.turnStartLock(sessionID)
	start.Lock()
	defer start.Unlock()

	w.mu.Lock()
	if w.busy[sessionID] {
		// A ready sideband queue owns busy-prompt admission: submit it as a
		// native queue item so it appears in (and is editable from) the
		// queue panel. Hidden continuations stay out of the visible queue and
		// fall through to the existing local/extension path. When the
		// sideband queue is absent, the negotiated ACP queue extension and
		// client queue fallback are unchanged.
		hidden := ctx != nil && message.HiddenUserMessage(ctx)
		if w.SidebandQueueAvailable() && !hidden {
			w.mu.Unlock()
			w.rememberPromptTitle(sessionID, prompt)
			images, imageErr := w.resolveAction(ActionPromptImages, sessionID)
			if imageErr != nil {
				images = Strategy{Kind: StrategyPromptImagePaths}
			}
			submitCtx := ctx
			if submitCtx == nil {
				submitCtx = context.Background()
			}
			content := queueContentFromPrompt(prompt, attachments, images.Kind == StrategyPromptImages)
			_, err := w.SubmitQueueItem(submitCtx, sessionID, content, QueueModeQueue)
			return err
		}
		// Resolve the queue action through the strategy table. When the
		// agent negotiated the queue extension it owns queueing, so submit
		// directly; otherwise hold the prompt in the client queue until the
		// running turn returns.
		queue, err := w.Resolve(ActionQueue)
		if err == nil && queue.Kind == StrategyNativeQueue {
			w.mu.Unlock()
			w.rememberPromptTitle(sessionID, prompt)
			// The first turn holds the admission lock until beginTurn marks
			// the session loaded, so a busy session is already loaded here.
			// Echo synchronously so the user message exists as soon as
			// AgentRun returns, matching the first-turn contract.
			next := w.beginTurn(sessionID, prompt, attachments)
			go w.finishNativeTurn(sessionID, next)
			return nil
		}
		w.enqueuePromptLocked(sessionID, prompt, attachments)
		w.mu.Unlock()
		return nil
	}
	w.mu.Unlock()

	w.rememberPromptTitle(sessionID, prompt)

	// A prompt can reach a session before any read has loaded it (a fast
	// submit while the session opens). beginTurn marks the session loaded,
	// so loading here is the last chance to restore a resume-only agent's
	// cached transcript; otherwise the next flush overwrites it with just
	// this turn. ensureLoaded may call the agent, so it runs without w.mu
	// and without marking the session busy: a hung load is bounded by
	// ensureLoaded's timeout and must not pin a turn or spinner in busy.
	if err := w.ensureLoaded(ctx, sessionID); err != nil {
		slog.Error("ACP session load failed before prompt", "error", err, "sessionId", sessionID)
		summary := sanitizeTurnError(err)
		complete := RunComplete{
			SessionID: sessionID,
			Error:     summary,
			Cancelled: errors.Is(err, context.Canceled),
		}
		w.emit(pubsub.Event[RunComplete]{
			Type:    pubsub.UpdatedEvent,
			Payload: complete,
		})
		return &sanitizedError{msg: summary, err: err}
	}

	// Echo the first turn synchronously: callers expect the user message to
	// exist as soon as AgentRun returns. Queued turns echo when they start.
	first := w.beginTurn(sessionID, prompt, attachments)
	go w.runTurns(sessionID, first)
	return nil
}

// runTurns runs one client-queued turn chain, keeping the session busy across
// the handoff so the UI never sees an idle gap between a turn and the prompt
// waiting for it. If native-queued turns are still active when this chain
// ends, they keep the session busy and drain any remaining client queue.
func (w *ACPWorkspace) runTurns(sessionID string, first turn) {
	current := first
	for {
		w.finishTurn(sessionID, current)
		w.mu.Lock()
		w.removeActiveTurnLocked(sessionID, current.active)
		if len(w.activeTurns[sessionID]) > 0 {
			w.mu.Unlock()
			return
		}
		next, ok := w.nextQueuedPromptLocked(sessionID)
		if !ok {
			w.busy[sessionID] = false
			w.mu.Unlock()
			return
		}
		w.mu.Unlock()
		current = w.beginTurn(sessionID, next.text, next.attachments)
	}
}

// finishNativeTurn runs one prompt submitted directly to an agent that
// negotiated the queue extension, then retires its active-turn slot. The
// agent owns ordering; the client only keeps the local projection aligned.
func (w *ACPWorkspace) finishNativeTurn(sessionID string, current turn) {
	w.finishTurn(sessionID, current)
	w.mu.Lock()
	w.removeActiveTurnLocked(sessionID, current.active)
	if len(w.activeTurns[sessionID]) > 0 {
		w.mu.Unlock()
		return
	}
	next, ok := w.nextQueuedPromptLocked(sessionID)
	if ok {
		w.mu.Unlock()
		nextTurn := w.beginTurn(sessionID, next.text, next.attachments)
		go w.finishNativeTurn(sessionID, nextTurn)
		return
	}
	w.busy[sessionID] = false
	w.mu.Unlock()
}

// beginTurn builds the prompt payload, echoes the user message, and creates
// the assistant message the agent will stream into.
func (w *ACPWorkspace) beginTurn(sessionID, prompt string, attachments []message.Attachment) turn {
	images, err := w.resolveAction(ActionPromptImages, sessionID)
	if err != nil {
		images = Strategy{Kind: StrategyPromptImagePaths}
	}
	payload := buildPromptPayload(prompt, attachments, images)
	if payload.ImageFallbacks > 0 {
		// Keep a breadcrumb: the agent sees only paths, so it cannot look
		// at the image itself.
		slog.Warn("ACP: agent does not accept image blocks; sending paths instead",
			"images", payload.ImageFallbacks)
		w.imageWarnOnce.Do(func() {
			w.emitWarning(sessionID, "Image attachments were sent as file paths because the agent does not accept image blocks.", true)
		})
	}
	if payload.ImageUnsent > 0 {
		// A pasted image with no local path cannot even degrade to @path;
		// tell the user instead of silently dropping it.
		slog.Warn("ACP: image attachments could not be sent to this agent",
			"images", payload.ImageUnsent)
		w.imageUnsentWarnOnce.Do(func() {
			w.emitWarning(sessionID, "Some image attachments could not be sent because the agent does not accept images and the attachment has no local file path.", false)
		})
	}

	user := message.Message{
		ID:        w.nextID("msg"),
		Role:      message.User,
		SessionID: sessionID,
		Parts:     payload.Parts,
		CreatedAt: time.Now().Unix(),
	}
	assistant := message.Message{
		ID:        w.nextID("msg"),
		Role:      message.Assistant,
		SessionID: sessionID,
		Parts:     []message.ContentPart{},
		CreatedAt: time.Now().Unix(),
	}
	active := &activeTurn{assistantID: assistant.ID, prompt: prompt}

	w.mu.Lock()
	meta := w.assistantMetadataLocked(sessionID)
	assistant.Model = meta.Model
	assistant.ModelName = meta.ModelName
	assistant.Provider = meta.Provider
	active.id = w.nextItemTurnIDLocked(sessionID)
	delete(w.replayTurnIDs, sessionID)
	w.messages[sessionID] = append(w.messages[sessionID], user, assistant)
	w.recordTurnStartLocked(sessionID, user.ID)
	w.recordPendingLocalUserPromptLocked(sessionID, prompt, user.ID)
	w.setNativeUserMessageIDsLocked(sessionID, false)
	if w.busy == nil {
		w.busy = make(map[string]bool)
	}
	if w.replay == nil {
		w.replay = make(map[string]bool)
	}
	if w.loaded == nil {
		w.loaded = make(map[string]bool)
	}
	w.busy[sessionID] = true
	w.replay[sessionID] = false
	w.loaded[sessionID] = true
	if w.activeTurns == nil {
		w.activeTurns = make(map[string][]*activeTurn)
	}
	w.activeTurns[sessionID] = append(w.activeTurns[sessionID], active)
	w.mu.Unlock()
	w.emit(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: user})
	w.emit(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: assistant})
	w.markTranscriptDirty(sessionID)
	return turn{payload: payload, assistant: assistant, active: active}
}

// removeActiveTurnLocked retires one in-flight turn slot. The caller holds
// w.mu.
func (w *ACPWorkspace) removeActiveTurnLocked(sessionID string, target *activeTurn) {
	list := w.activeTurns[sessionID]
	if len(list) == 0 {
		return
	}
	if target == nil {
		list = list[1:]
	} else {
		for i, entry := range list {
			if entry == target {
				list = append(list[:i], list[i+1:]...)
				break
			}
		}
	}
	if len(list) == 0 {
		delete(w.activeTurns, sessionID)
		return
	}
	w.activeTurns[sessionID] = list
}

// sendPrompt is the session/prompt transport, falling back to the ACP client
// outside tests.
func (w *ACPWorkspace) sendPrompt(ctx context.Context, req acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
	if w.promptCall != nil {
		return w.promptCall(ctx, req)
	}
	if w.client == nil {
		return acpsdk.PromptResponse{}, errors.New("ACP client is not running")
	}
	return w.client.Prompt(ctx, req)
}

// finishTurn sends one session/prompt and reports its outcome. It never
// throws: a failed prompt still retires the turn so the next queued prompt
// can run.
func (w *ACPWorkspace) finishTurn(sessionID string, current turn) {
	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	promptCtx, promptCancel := context.WithCancel(ctx)
	defer promptCancel()

	// Watch for idle stalls and for an explicit cancel the agent ignores.
	// The watcher only emits TurnStalled while the prompt is still running;
	// it never aborts a legitimately working turn on its own.
	idleTimeout := turnIdleTimeout()
	watcher := newTurnWatcher()
	w.registerTurnWatcher(sessionID, watcher)
	go w.watchTurn(sessionID, watcher, idleTimeout)

	type promptResult struct {
		resp acpsdk.PromptResponse
		err  error
	}

	var (
		resp         acpsdk.PromptResponse
		err          error
		forceRetired bool
		agentExited  bool
	)
	if exitErr := w.agentExitErr(); exitErr != nil {
		// The agent was already gone before this turn started.
		agentExited = true
		err = exitErr
	} else {
		resultCh := make(chan promptResult, 1)
		go func() {
			resp, err := w.sendPrompt(promptCtx, acpsdk.PromptRequest{
				SessionId: acpsdk.SessionId(sessionID),
				Prompt:    current.payload.Blocks,
			})
			resultCh <- promptResult{resp: resp, err: err}
		}()

		select {
		case result := <-resultCh:
			resp, err = result.resp, result.err
		case <-watcher.forceRetire:
			forceRetired = true
			promptCancel()
		case <-w.agentExitChan():
			agentExited = true
			err = w.agentExitErr()
			if err == nil {
				err = errors.New("agent exited unexpectedly")
			}
			promptCancel()
		}
	}
	promptCancel()
	// Retire the watcher before finalizing so no stall event can arrive after
	// the Finish part and RunComplete.
	w.unregisterTurnWatcher(sessionID, watcher)

	var complete RunComplete
	var finishReason message.FinishReason
	var finishMessage, finishDetails string
	var lastStop string
	if err != nil && w.agentExitErr() != nil {
		// A peer-disconnected error raced the exit callback: report the
		// process exit cause, never a silent cancellation.
		agentExited = true
		err = w.agentExitErr()
	}
	switch {
	case forceRetired:
		lastStop = "cancelled"
		complete.Cancelled = true
		finishReason = message.FinishReasonCanceled
	case agentExited:
		lastStop = "error"
		sanitized := sanitizeTurnError(err)
		complete.Error = sanitized
		finishReason = message.FinishReasonError
		finishMessage = sanitized
		if tail := w.agentExitStderr(); len(tail) > 0 {
			finishDetails = strings.Join(tail, "\n")
		}
	case err != nil:
		sanitized := sanitizeTurnError(err)
		cancelled := errors.Is(err, context.Canceled) || errors.Is(err, ctx.Err())
		if cancelled {
			lastStop = "cancelled"
			complete.Cancelled = true
			finishReason = message.FinishReasonCanceled
		} else {
			lastStop = "error"
			complete.Error = sanitized
			finishReason = message.FinishReasonError
			finishMessage = sanitized
		}
	case resp.StopReason == acpsdk.StopReasonCancelled:
		lastStop = string(resp.StopReason)
		complete.Cancelled = true
		finishReason = message.FinishReasonCanceled
	default:
		lastStop = string(resp.StopReason)
		finishReason = finishReasonForStop(resp.StopReason)
	}

	w.mu.Lock()
	if w.lastStop == nil {
		w.lastStop = make(map[string]string)
	}
	w.lastStop[sessionID] = lastStop
	w.mu.Unlock()
	if err != nil {
		// The raw error lives only in logs; events and the finish part carry
		// the sanitized single-line summary.
		slog.Error("ACP prompt failed", "error", err, "sessionId", sessionID)
	}
	if forceRetired {
		slog.Warn("ACP prompt force-retired after cancel grace expired", "sessionId", sessionID)
	}

	// A thought block can end without answer content (canceled turn, a
	// thinking-only reply). Stamp it so the footer stops ticking.
	w.finishReasoning(sessionID)

	// Stamp the terminal Finish part on the turn's current assistant message
	// before emitting anything: the UI derives the spinner, error/cancel
	// banner and footer from it.
	targetID := current.assistant.ID
	if current.active != nil && current.active.assistantID != "" {
		targetID = current.active.assistantID
	}
	stamped, ok := w.stampTurnFinish(sessionID, targetID, finishReason, finishMessage, finishDetails)
	if ok {
		w.markTranscriptDirty(sessionID)
		w.emit(pubsub.Event[message.Message]{
			Type:    pubsub.UpdatedEvent,
			Payload: stamped,
		})
	}
	complete.SessionID = sessionID
	if complete.Text == "" {
		complete.Text = w.turnAssistantText(sessionID, current.assistant.ID)
	}
	// When this is the session's last turn, clear busy before announcing the
	// completion so a busy probe triggered by RunComplete cannot observe the
	// retired turn as still running. Queued or concurrent native turns keep
	// the session busy.
	w.mu.Lock()
	if len(w.activeTurns[sessionID]) <= 1 && len(w.queued[sessionID]) == 0 && w.busy != nil {
		w.busy[sessionID] = false
	}
	w.mu.Unlock()
	w.emit(pubsub.Event[RunComplete]{
		Type:    pubsub.UpdatedEvent,
		Payload: complete,
	})
	// A completed turn is the most important write: the next process must
	// see it even if it arrives before the next periodic flush.
	w.flushTranscript(sessionID)
}

// finishReasonForStop maps a successful ACP stop reason to the domain finish
// reason the TUI understands.
func finishReasonForStop(stop acpsdk.StopReason) message.FinishReason {
	switch stop {
	case acpsdk.StopReasonMaxTokens:
		return message.FinishReasonMaxTokens
	case acpsdk.StopReasonRefusal:
		return message.FinishReasonContentFilter
	case acpsdk.StopReasonCancelled:
		return message.FinishReasonCanceled
	default:
		return message.FinishReasonEndTurn
	}
}

// stampTurnFinish replaces the finish part on the turn's current assistant
// message and returns the updated snapshot. When targetID is missing it falls
// back to the newest assistant message so a finished turn never leaves a
// spinner behind.
func (w *ACPWorkspace) stampTurnFinish(sessionID, targetID string, reason message.FinishReason, msg, details string) (message.Message, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	msgs := w.messages[sessionID]
	idx := -1
	for i := range msgs {
		if msgs[i].Role == message.Assistant && msgs[i].ID == targetID {
			idx = i
			break
		}
	}
	if idx < 0 {
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == message.Assistant {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		return message.Message{}, false
	}
	target := &msgs[idx]
	w.fillAssistantMetadata(target, w.assistantMetadataLocked(sessionID))
	target.AddFinish(reason, msg, details)
	target.UpdatedAt = time.Now().Unix()
	return *target, true
}

// newTurnWatcher builds a watcher seeded with the current time.
func newTurnWatcher() *turnWatcher {
	tw := &turnWatcher{
		activity:    make(chan struct{}, 1),
		cancelCh:    make(chan struct{}),
		forceRetire: make(chan struct{}),
		done:        make(chan struct{}),
	}
	tw.lastActivity.Store(time.Now().UnixNano())
	return tw
}

// registerTurnWatcher adds tw to the session's watchers and honours a cancel
// that arrived before the watcher existed.
func (w *ACPWorkspace) registerTurnWatcher(sessionID string, tw *turnWatcher) {
	w.mu.Lock()
	if w.turnWatchers == nil {
		w.turnWatchers = make(map[string][]*turnWatcher)
	}
	w.turnWatchers[sessionID] = append(w.turnWatchers[sessionID], tw)
	cancelled := !w.turnCancelPending[sessionID].IsZero()
	if cancelled {
		delete(w.turnCancelPending, sessionID)
	}
	w.mu.Unlock()
	if cancelled {
		tw.requestCancel()
	}
}

// unregisterTurnWatcher removes tw and clears any pending cancel once no
// watcher remains for the session.
func (w *ACPWorkspace) unregisterTurnWatcher(sessionID string, tw *turnWatcher) {
	close(tw.done)
	w.mu.Lock()
	list := w.turnWatchers[sessionID]
	for i, entry := range list {
		if entry == tw {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(w.turnWatchers, sessionID)
		delete(w.turnCancelPending, sessionID)
	} else {
		w.turnWatchers[sessionID] = list
	}
	w.mu.Unlock()
}

// noteTurnActivity resets the idle timer of every watcher for sessionID.
func (w *ACPWorkspace) noteTurnActivity(sessionID string) {
	now := time.Now().UnixNano()
	w.mu.Lock()
	watchers := append([]*turnWatcher(nil), w.turnWatchers[sessionID]...)
	w.mu.Unlock()
	for _, tw := range watchers {
		tw.touch(now)
	}
}

// requestCancel arms the cancel grace period, once.
func (tw *turnWatcher) requestCancel() {
	tw.cancelOnce.Do(func() {
		close(tw.cancelCh)
	})
}

// touch records agent activity and wakes the watcher to reset its idle timer.
func (tw *turnWatcher) touch(now int64) {
	tw.lastActivity.Store(now)
	select {
	case tw.activity <- struct{}{}:
	default:
	}
}

// watchTurn emits TurnStalled after the configured idle window and force-
// retires the prompt when a cancel is not honoured within the grace period.
func (w *ACPWorkspace) watchTurn(sessionID string, tw *turnWatcher, idle time.Duration) {
	cancelCh := tw.cancelCh
	idleTimer := time.NewTimer(idle)
	defer idleTimer.Stop()
	var graceTimer *time.Timer
	var graceC <-chan time.Time
	stalled := false

	stopTimer := func(t *time.Timer) {
		if t == nil {
			return
		}
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
	}
	resetIdle := func(d time.Duration) {
		stopTimer(idleTimer)
		idleTimer.Reset(d)
	}
	for {
		select {
		case <-tw.done:
			stopTimer(graceTimer)
			return
		case <-tw.activity:
			stalled = false
			resetIdle(idle)
		case <-idleTimer.C:
			if stalled {
				continue
			}
			elapsed := time.Since(time.Unix(0, tw.lastActivity.Load()))
			if elapsed < idle {
				idleTimer.Reset(idle - elapsed)
				continue
			}
			stalled = true
			w.emit(pubsub.Event[TurnStalled]{
				Type: pubsub.UpdatedEvent,
				Payload: TurnStalled{
					SessionID:   sessionID,
					Elapsed:     elapsed,
					IdleTimeout: idle,
				},
			})
		case <-cancelCh:
			cancelCh = nil
			if graceTimer == nil {
				graceTimer = time.NewTimer(turnCancelGrace())
				graceC = graceTimer.C
			}
		case <-graceC:
			close(tw.forceRetire)
			stopTimer(graceTimer)
			return
		}
	}
}

// finishReasoning stamps FinishedAt on every assistant thought block that is
// still open and announces the updated messages. It is idempotent: a block
// that already ended on its first answer text, tool call, or image is left
// untouched. This is the last-resort caller; the streaming paths finish the
// block as soon as answer content arrives.
func (w *ACPWorkspace) finishReasoning(sessionID string) {
	w.mu.Lock()
	var updated []message.Message
	for i := range w.messages[sessionID] {
		msg := &w.messages[sessionID][i]
		if msg.Role != message.Assistant {
			continue
		}
		reasoning := msg.ReasoningContent()
		if reasoning.StartedAt == 0 || reasoning.FinishedAt != 0 {
			continue
		}
		msg.FinishThinking()
		msg.UpdatedAt = time.Now().Unix()
		updated = append(updated, *msg)
	}
	w.mu.Unlock()
	if len(updated) == 0 {
		return
	}
	w.markTranscriptDirty(sessionID)
	for _, snapshot := range updated {
		w.emit(pubsub.Event[message.Message]{Type: pubsub.UpdatedEvent, Payload: snapshot})
	}
}

func (w *ACPWorkspace) messageByID(sessionID, id string) message.Message {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range w.messages[sessionID] {
		if m.ID == id {
			return m
		}
	}
	return message.Message{ID: id, SessionID: sessionID, Role: message.Assistant}
}

// turnAssistantText joins the text of every assistant message the turn
// streamed, starting at firstAssistantID. A turn can now end in a message
// split off after its tools, so reading only the message created at prompt
// time would lose the conclusion (and a ready-plan marker in it).
func (w *ACPWorkspace) turnAssistantText(sessionID, firstAssistantID string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var b strings.Builder
	started := false
	for _, m := range w.messages[sessionID] {
		if !started {
			if m.ID != firstAssistantID {
				continue
			}
			started = true
		}
		if m.Role == message.Assistant {
			b.WriteString(m.Content().Text)
		}
	}
	return b.String()
}

// AgentRunShellCommand runs a `!` command in the local shell. It never
// reaches the agent: no session/prompt is sent, no permission is asked and
// the agent's turn is never cancelled. termWidth is unused because the local
// runner has no PTY; it stays in the interface for the other implementation.
func (w *ACPWorkspace) AgentRunShellCommand(ctx context.Context, sessionID, command string, _ int, onProgress func(string)) (ShellCommandResponse, error) {
	res, err := w.bang.Run(ctx, sessionID, command, onProgress)
	// A cancelled command still produced partial output worth keeping. 130
	// is the conventional SIGINT status the transcript should show.
	exitCode := res.ExitCode
	if errors.Is(err, context.Canceled) {
		exitCode = 130
	}
	w.appendLocalShell(sessionID, command, res.Output, exitCode)
	return ShellCommandResponse{Output: res.Output, ExitCode: exitCode}, err
}

// appendLocalShell records a `!` command in the session's local transcript.
// The output is display-only: the agent owns its context, so nothing here is
// ever sent to it. The UI skips the stored copy of a command it ran live, so
// the item is not rendered twice.
func (w *ACPWorkspace) appendLocalShell(sessionID, command, output string, exitCode int) {
	if sessionID == "" {
		return
	}
	msg := message.Message{
		ID:        w.nextID("msg"),
		Role:      message.User,
		SessionID: sessionID,
		Parts: []message.ContentPart{message.ShellCommand{
			Command:  command,
			Output:   output,
			ExitCode: exitCode,
		}},
		CreatedAt: time.Now().Unix(),
	}
	w.mu.Lock()
	w.messages[sessionID] = append(w.messages[sessionID], msg)
	w.mu.Unlock()
	w.emit(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: msg})
	w.markTranscriptDirty(sessionID)
}

// systemPromptBlock renders the project and user context files for the
// workspace directory. Extra context_paths from options.context_paths are
// merged in as project files; the loader deduplicates the defaults they are
// prepended with.
func (w *ACPWorkspace) systemPromptBlock() string {
	if w.cwd == "" {
		return ""
	}
	var globalDirs, extra []string
	if cfg := w.Config(); cfg != nil && cfg.Options != nil {
		globalDirs = cfg.Options.GlobalContextPaths
		extra = cfg.Options.ContextPaths
	}
	block, _ := contextfiles.Load(w.cwd, globalDirs, extra...)
	return block
}

// buildSystemPrompt resolves the system-prompt action through the strategy
// table and builds the append-only system prompt request when that strategy
// is selected. When context files exist but the agent cannot accept a system
// prompt, the strategy falls back to dropping them with a one-time warning.
func (w *ACPWorkspace) buildSystemPrompt(sessionID string) (*acpsdk.SystemPrompt, bool) {
	prompt := w.systemPromptBlock()
	if prompt == "" {
		return nil, false
	}
	strategy, err := w.resolveAction(ActionSystemPrompt, sessionID)
	if err == nil && strategy.Kind == StrategySystemPromptAppend {
		return &acpsdk.SystemPrompt{
			Mode:    acpsdk.SystemPromptModeAppend,
			Content: []acpsdk.ContentBlock{acpsdk.TextBlock(prompt)},
		}, true
	}
	w.warnSystemPromptUnsupported(sessionID)
	return nil, false
}

// agentManagesContextFiles reports whether the connected agent loads
// workspace and user instruction files itself, so Crush must not warn that
// context files were dropped. DSH's dsh-acp deliberately omits
// sessionCapabilities.systemPrompt, but DSH's own
// @deepseek-ai/dsh-agent-instructions plugin reads $DSH_HOME/AGENTS.md, the
// agents-home AGENTS.md, and project AGENTS.md/CLAUDE.md (plus .local
// variants) as durable model context. Its loader is authoritative, so
// double-sending the block or claiming it was not sent would be wrong.
//
// The DSH flavor comes from the initialize identity and is available before
// the first session is created. A live DSH sideband is an independent
// handshake-level signal for an agent whose initialize name did not match a
// known flavor. Absence of both falls back to warning.
func (w *ACPWorkspace) agentManagesContextFiles() bool {
	flavorID := agents.GenericID
	if w.agentFlavor != nil {
		flavorID = w.agentFlavor.ID
	} else if name := cmp.Or(w.agentInfo.Name, w.agentName); name != "" {
		// Directly constructed workspaces in tests may carry only identity.
		flavorID = agents.Detect(&acpsdk.Implementation{Name: name}, nil).ID
	}
	if flavorID == agents.DSHID {
		return true
	}
	return w.SidebandActive()
}

// warnSystemPromptUnsupported reports, once, that context files are being
// dropped because the agent did not advertise systemPrompt support. Agents
// that manage context files themselves are never warned; returning before
// promptWarnOnce is consumed lets a later session still warn if the agent
// turns out not to self-manage.
func (w *ACPWorkspace) warnSystemPromptUnsupported(sessionID string) {
	if w.agentManagesContextFiles() {
		return
	}
	w.promptWarnOnce.Do(func() {
		slog.Warn("ACP agent does not accept systemPrompt; context files are not sent",
			"agent", w.agentName)
		w.emitWarning(sessionID, "Context files were not sent because the agent does not support systemPrompt.", true)
	})
}

// warnResumeAsNew reports, once, that the agent can neither replay nor
// reattach a session, so it opens as a new session without agent history.
func (w *ACPWorkspace) warnResumeAsNew(sessionID string) {
	w.resumeWarnOnce.Do(func() {
		set := w.capabilitySet()
		load := set.Get(capability.LoadSession)
		resume := set.Get(capability.ResumeSession)
		slog.Warn("ACP agent cannot load or resume sessions; opening as new",
			"loadState", load.State.String(),
			"loadReason", load.Reason,
			"resumeState", resume.State.String(),
			"resumeReason", resume.Reason)
		w.emitWarning(sessionID, "This session opened without history because the agent cannot load or resume sessions.", true)
	})
}

// AgentCancel asks the agent to stop the current turn.
func (w *ACPWorkspace) AgentCancel(sessionID string) {
	// Arm the cancel grace path immediately, independent of whether the wire
	// notification succeeds: a hung agent that ignores session/cancel must
	// still be force-retired after the grace period.
	w.signalTurnCancel(sessionID)
	strategy, err := w.Resolve(ActionCancel)
	if err != nil {
		slog.Warn("ACP cancel unavailable", "sessionId", sessionID, "error", err)
		w.emitWarning(sessionID, "Could not cancel the turn: "+sanitizeTurnError(err), false)
		return
	}
	if strategy.Kind != StrategySessionCancel {
		slog.Warn("ACP cancel strategy is not supported", "sessionId", sessionID, "strategy", strategy.Kind)
		w.emitWarning(sessionID, "Could not cancel the turn: the agent does not support session/cancel.", false)
		return
	}
	cancel := w.cancelCall
	if cancel == nil {
		if w.client == nil {
			slog.Warn("ACP cancel failed", "sessionId", sessionID, "error", "ACP client is not running")
			w.emitWarning(sessionID, "Could not cancel the turn: the agent process is not running.", false)
			return
		}
		cancel = w.client.Cancel
	}
	if err := cancel(w.ctx, acpsdk.CancelNotification{SessionId: acpsdk.SessionId(sessionID)}); err != nil {
		slog.Warn("ACP cancel failed", "sessionId", sessionID, "error", err)
		w.emitWarning(sessionID, "Could not cancel the turn: "+sanitizeTurnError(err), false)
	}
}

// signalTurnCancel closes the cancel channel of every in-flight watcher for
// sessionID and remembers the request in case a turn has begun but has not
// registered its watcher yet.
func (w *ACPWorkspace) signalTurnCancel(sessionID string) {
	w.mu.Lock()
	watchers := append([]*turnWatcher(nil), w.turnWatchers[sessionID]...)
	if len(watchers) == 0 && (len(w.activeTurns[sessionID]) > 0 || w.busy[sessionID]) {
		if w.turnCancelPending == nil {
			w.turnCancelPending = make(map[string]time.Time)
		}
		w.turnCancelPending[sessionID] = time.Now()
	}
	w.mu.Unlock()
	for _, tw := range watchers {
		tw.requestCancel()
	}
}

// AgentIsBusy reports whether any session is running a turn.
func (w *ACPWorkspace) AgentIsBusy() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, b := range w.busy {
		if b {
			return true
		}
	}
	return false
}

// AgentIsSessionBusy reports whether one session is running a turn.
func (w *ACPWorkspace) AgentIsSessionBusy(sessionID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.busy[sessionID]
}

// AgentModel reports the model the agent currently runs for the session the
// UI is viewing, when the agent advertises one.
func (w *ACPWorkspace) AgentModel() AgentModel {
	w.mu.Lock()
	model := w.agentModelLocked(w.sessionIDLocked())
	w.mu.Unlock()
	return model
}

// agentModelLocked resolves the model for sessionID and reports the agent
// identity. Callers must hold w.mu.
func (w *ACPWorkspace) agentModelLocked(sessionID string) AgentModel {
	options := w.options[sessionID]
	agent := cmp.Or(w.agentName, "acp")
	option, ok := modelOption(configOptionsFromACP(options))
	if !ok {
		return AgentModel{Agent: agent}
	}
	value := option.CurrentValue()
	return AgentModel{
		Agent: agent,
		// The protocol carries a label for each config option value; it is
		// the best display name available.
		Name: value.Label,
		ModelCfg: ModelCfg{
			Model: value.Value,
		},
	}
}

// assistantMetadata is the agent/model metadata stamped on assistant messages
// so the footer can name the model that served a turn. Callers must hold w.mu.
type assistantMetadata struct {
	Model     string
	ModelName string
	Provider  string
}

// assistantMetadataLocked snapshots the current agent/model metadata for
// sessionID. When the agent advertises no model option the snapshot stays
// empty so the footer falls back honestly instead of inventing a model.
// Callers must hold w.mu.
func (w *ACPWorkspace) assistantMetadataLocked(sessionID string) assistantMetadata {
	model := w.agentModelLocked(sessionID)
	if model.ModelCfg.Model == "" {
		return assistantMetadata{}
	}
	return assistantMetadata{
		Model:     model.ModelCfg.Model,
		ModelName: cmp.Or(model.Name, model.ModelCfg.Model),
		Provider:  model.Agent,
	}
}

// fillAssistantMetadata fills only empty metadata fields so an existing
// model/name/provider is never overwritten. Callers must hold w.mu.
func (w *ACPWorkspace) fillAssistantMetadata(msg *message.Message, meta assistantMetadata) {
	if msg.Model == "" {
		msg.Model = meta.Model
	}
	if msg.ModelName == "" {
		msg.ModelName = meta.ModelName
	}
	if msg.Provider == "" {
		msg.Provider = meta.Provider
	}
}

// AgentIsReady reports whether the client is usable and its process is still
// alive.
func (w *ACPWorkspace) AgentIsReady() bool {
	if w.ctx != nil && w.ctx.Err() != nil {
		return false
	}
	return w.agentExitErr() == nil
}

// AgentReadyErr reports why the agent is unavailable, if it is.
func (w *ACPWorkspace) AgentReadyErr() error {
	if err := w.agentExitErr(); err != nil {
		return fmt.Errorf("%w: %v", ErrServerUnreachable, err)
	}
	if w.ctx != nil {
		if err := w.ctx.Err(); err != nil {
			return fmt.Errorf("%w: %v", ErrServerUnreachable, err)
		}
	}
	return nil
}

// AgentSetMain switches the active agent. The external agent decides.
func (w *ACPWorkspace) AgentSetMain(string) error { return nil }

// UpdateAgentModel refreshes the model list. Not needed here.
func (w *ACPWorkspace) UpdateAgentModel(context.Context) error { return nil }

// InitCoderAgent is a no-op: the agent is already running.
func (w *ACPWorkspace) InitCoderAgent(context.Context) error { return nil }

// InitCoderAgentNonInteractive is a no-op.
func (w *ACPWorkspace) InitCoderAgentNonInteractive(context.Context) error { return nil }

// --- Permissions ---

// PermissionGrant approves the pending request once.
func (w *ACPWorkspace) PermissionGrant(perm permission.PermissionRequest) bool {
	return w.resolvePermission(perm.ID, true, false)
}

// PermissionGrantPersistent approves the pending request and remembers it.
func (w *ACPWorkspace) PermissionGrantPersistent(perm permission.PermissionRequest) bool {
	return w.resolvePermission(perm.ID, true, true)
}

// PermissionDeny rejects the pending request.
func (w *ACPWorkspace) PermissionDeny(perm permission.PermissionRequest) bool {
	return w.resolvePermission(perm.ID, false, false)
}

// PermissionSelectOption resolves the pending request with the exact option
// the agent advertised. It returns false when the request is no longer
// pending or the agent did not offer that option, so a stale dialog cannot
// put an unknown ID on the wire.
func (w *ACPWorkspace) PermissionSelectOption(perm permission.PermissionRequest, optionID string) bool {
	w.permMu.Lock()
	p, ok := w.pending[perm.ID]
	if !ok {
		w.permMu.Unlock()
		return false
	}
	option, ok := acpOptionByID(p.options, optionID)
	if !ok {
		w.permMu.Unlock()
		return false
	}
	delete(w.pending, perm.ID)
	w.permMu.Unlock()

	resolution := permissionResolution{
		optionID: option.OptionId,
		allow:    acpOptionAllows(option),
	}
	select {
	case p.result <- resolution:
	default:
	}
	return true
}

func (w *ACPWorkspace) resolvePermission(id string, allow, persistent bool) bool {
	w.permMu.Lock()
	p, ok := w.pending[id]
	if ok {
		delete(w.pending, id)
	}
	w.permMu.Unlock()
	if !ok {
		return false
	}
	resolution := permissionResolution{
		optionID: acpOptionForDecision(p.options, allow, persistent),
		allow:    allow,
	}
	select {
	case p.result <- resolution:
	default:
	}
	return true
}

// PermissionMode reports the current mode.
func (w *ACPWorkspace) PermissionMode() permission.PermissionMode {
	w.permMu.Lock()
	defer w.permMu.Unlock()
	return w.permMode
}

// PermissionSetMode sets the current mode and, when the agent advertises
// session modes, asks it to switch as well. A failed switch keeps the
// previous local mode and emits a PermissionModeWarning so the UI badge never
// claims a mode the agent did not enter.
func (w *ACPWorkspace) PermissionSetMode(mode permission.PermissionMode) {
	modeID := "ask"
	if mode != permission.PermissionModeNormal {
		modeID = "code"
	}
	w.mu.Lock()
	sessionID := w.current
	if sessionID == "" && len(w.order) > 0 {
		sessionID = w.order[len(w.order)-1]
	}
	w.mu.Unlock()
	if sessionID == "" {
		w.permMu.Lock()
		w.permMode = mode
		w.permMu.Unlock()
		return
	}

	w.permMu.Lock()
	previous := w.permMode
	w.permMu.Unlock()
	req := acpsdk.SetSessionModeRequest{
		SessionId: acpsdk.SessionId(sessionID),
		ModeId:    acpsdk.SessionModeId(modeID),
	}
	var switchErr error
	switch {
	case w.setModeCall != nil:
		_, switchErr = w.setModeCall(w.ctx, req)
	case w.client == nil:
		switchErr = errors.New("the agent process is not running")
	default:
		_, switchErr = w.client.SetMode(w.ctx, req)
	}
	if switchErr != nil {
		slog.Warn("ACP set mode failed", "error", switchErr, "mode", modeID)
		w.permMu.Lock()
		if w.permMode == mode {
			w.permMode = previous
		}
		kept := w.permMode
		w.permMu.Unlock()
		w.emit(PermissionModeWarning{
			SessionID: sessionID,
			Requested: mode,
			Kept:      kept,
			Message: fmt.Sprintf("Could not switch the agent to %s mode: %s. Still in %s mode.",
				permissionModeLabel(mode), sanitizeTurnError(switchErr), permissionModeLabel(kept)),
		})
		return
	}
	w.permMu.Lock()
	w.permMode = mode
	w.permMu.Unlock()
	w.mu.Lock()
	if w.modes == nil {
		w.modes = make(map[string]string)
	}
	w.modes[sessionID] = modeID
	w.mu.Unlock()
}

// permissionModeLabel names a permission mode for user-facing warnings.
func permissionModeLabel(mode permission.PermissionMode) string {
	switch mode {
	case permission.PermissionModeYolo:
		return "YOLO"
	case permission.PermissionModeSysadmin:
		return "Sysadmin"
	default:
		return "Normal"
	}
}

// handlePermission bridges an ACP permission request to the TUI modal.
func (w *ACPWorkspace) handlePermission(ctx context.Context, req acpsdk.RequestPermissionRequest) (acpsdk.RequestPermissionResponse, error) {
	id := string(req.ToolCall.ToolCallId)
	// A permission request is agent activity: the turn is waiting on the user,
	// not stalled.
	w.noteTurnActivity(string(req.SessionId))

	p := &pendingPermission{options: req.Options, result: make(chan permissionResolution, 1)}
	w.permMu.Lock()
	w.pending[id] = p
	w.permMu.Unlock()
	defer func() {
		w.permMu.Lock()
		approvalID := p.approvalID
		w.permMu.Unlock()
		w.forgetApprovalMetadata(id, approvalID)
	}()

	payload := acpPermissionRequest(id, req)
	if meta, ok := w.approvalMetadataFor(id, ""); ok {
		permission.ApplyApprovalMetadata(&payload, meta)
		if meta.ApprovalID != "" {
			w.permMu.Lock()
			p.approvalID = meta.ApprovalID
			w.permMu.Unlock()
		}
	}

	w.emit(pubsub.Event[permission.PermissionRequest]{
		Type:    pubsub.CreatedEvent,
		Payload: payload,
	})

	var resolution permissionResolution
	timedOut := false
	select {
	case resolution = <-p.result:
	case <-time.After(w.permissionTimeout):
		// Nobody answered: deny rather than block the agent forever. The
		// modal may have been dismissed without resolving the request.
		timedOut = true
	case <-ctx.Done():
		return acpsdk.RequestPermissionResponse{
			Outcome: acpsdk.RequestPermissionOutcome{
				Cancelled: &acpsdk.RequestPermissionOutcomeCancelled{},
			},
		}, nil
	case <-w.ctx.Done():
		return acpsdk.RequestPermissionResponse{
			Outcome: acpsdk.RequestPermissionOutcome{
				Cancelled: &acpsdk.RequestPermissionOutcomeCancelled{},
			},
		}, nil
	}

	if timedOut {
		slog.Warn("ACP permission request timed out; denying", "toolCall", id)
	}
	option := resolution.optionID
	if option == "" {
		option = acpOptionForDecision(req.Options, resolution.allow, false)
	}
	allow := resolution.allow
	if selected, ok := acpOptionByID(req.Options, string(option)); ok {
		// The advertised option is the authority on what the selection
		// means; a fallback bool is only a tiebreaker for clients that
		// cannot express an option.
		allow = acpOptionAllows(selected)
	}
	w.emit(pubsub.Event[permission.PermissionNotification]{
		Type: pubsub.UpdatedEvent,
		Payload: permission.PermissionNotification{
			SessionID:  string(req.SessionId),
			ToolCallID: id,
			Granted:    allow,
			Denied:     !allow,
			TimedOut:   timedOut,
		},
	})
	return acpsdk.RequestPermissionResponse{
		Outcome: acpsdk.RequestPermissionOutcome{
			Selected: &acpsdk.RequestPermissionOutcomeSelected{OptionId: option},
		},
	}, nil
}

// --- Host context / questions / pinentry / ssh ---

// --- Config ---

// Config returns the loaded configuration so UI panels can render. It reads
// through the store because in-place writes swap the live config pointer;
// the pointer cached at construction would go stale after any write.
func (w *ACPWorkspace) Config() *config.Config {
	if w.store != nil {
		return w.store.Config()
	}
	return w.cfg
}

// WorkingDir returns the session working directory.
func (w *ACPWorkspace) WorkingDir() string { return w.cwd }

// GitBranch returns an empty branch: the agent owns repository context.
func (w *ACPWorkspace) GitBranch(context.Context) (string, error) { return "", nil }

// Resolver returns the config's variable resolver.
func (w *ACPWorkspace) Resolver() config.VariableResolver {
	if w.store == nil {
		return nil
	}
	return w.store.Resolver()
}

// --- Config options ---

// ConfigOptions returns the options the agent advertised for the session
// the UI is viewing, in advertisement order.
func (w *ACPWorkspace) ConfigOptions() []ConfigOption {
	w.mu.Lock()
	raw := w.options[w.sessionIDLocked()]
	w.mu.Unlock()
	return configOptionsFromACP(raw)
}

// SetConfigOption switches one option the agent advertised and folds the
// response back into the cached option set. This is the user-initiated path:
// the value the agent ends up on is remembered for this agent so the next
// new session starts there.
func (w *ACPWorkspace) SetConfigOption(ctx context.Context, optionID, valueID string) error {
	w.mu.Lock()
	sessionID := w.sessionIDLocked()
	w.mu.Unlock()
	if sessionID == "" {
		return errors.New("no active session to configure")
	}
	return w.setConfigOption(ctx, sessionID, optionID, valueID, true)
}

// setConfigOption applies one option to sessionID and folds the response back
// into the cached option set. remember is true only for a user selection: the
// automatic restore on session/new passes false so it never rewrites the
// config it just read, which would loop and re-persist on every session.
func (w *ACPWorkspace) setConfigOption(ctx context.Context, sessionID, optionID, valueID string, remember bool) error {
	w.mu.Lock()
	raw := w.options[sessionID]
	w.mu.Unlock()
	option, ok := rawConfigOption(raw, optionID)
	if !ok {
		return fmt.Errorf("agent does not advertise config option %q", optionID)
	}

	var req acpsdk.SetSessionConfigOptionRequest
	switch {
	case option.Boolean != nil:
		value, err := strconv.ParseBool(valueID)
		if err != nil {
			return fmt.Errorf("config option %q is boolean, got %q", optionID, valueID)
		}
		req.Boolean = &acpsdk.SetSessionConfigOptionBoolean{
			SessionId: acpsdk.SessionId(sessionID),
			ConfigId:  acpsdk.SessionConfigId(optionID),
			Value:     value,
		}
	case option.Select != nil:
		req.ValueId = &acpsdk.SetSessionConfigOptionValueId{
			SessionId: acpsdk.SessionId(sessionID),
			ConfigId:  acpsdk.SessionConfigId(optionID),
			Value:     acpsdk.SessionConfigValueId(valueID),
		}
	default:
		return fmt.Errorf("config option %q has no value type", optionID)
	}

	client := w.configOptionClient()
	if client == nil {
		return errors.New("ACP client is not running")
	}
	resp, err := client.SetConfigOption(ctx, req)
	if err != nil {
		return fmt.Errorf("set config option %q: %w", optionID, err)
	}
	w.applyConfigOptions(sessionID, resp.ConfigOptions)
	if remember {
		w.rememberSelection(optionID, selectedConfigValue(resp.ConfigOptions, optionID, valueID))
	}
	return nil
}

// applyConfigOptions records the whole option set a session advertises. The
// UI refreshes immediately instead of waiting for the periodic busy probe.
func (w *ACPWorkspace) applyConfigOptions(sessionID string, options []acpsdk.SessionConfigOption) {
	w.applyConfigOptionsWithEmit(sessionID, options, true)
}

// applyConfigOptionsWithEmit stores one complete config option set and, when
// emit is true, announces it for the current session. Replayed updates pass
// emit=false so session/load folds state without emitting UI events.
func (w *ACPWorkspace) applyConfigOptionsWithEmit(sessionID string, options []acpsdk.SessionConfigOption, emit bool) {
	if sessionID == "" {
		return
	}
	stored := append([]acpsdk.SessionConfigOption(nil), options...)
	w.mu.Lock()
	w.options[sessionID] = stored
	announce := emit && (w.current == "" || w.current == sessionID)
	w.mu.Unlock()
	if announce {
		w.emit(pubsub.Event[[]ConfigOption]{
			Type:    pubsub.UpdatedEvent,
			Payload: configOptionsFromACP(stored),
		})
	}
}

// sessionIDLocked returns the session the UI views, falling back to the most
// recently created one before the UI reports its choice. Callers must hold
// w.mu.
func (w *ACPWorkspace) sessionIDLocked() string {
	if w.current != "" {
		return w.current
	}
	if len(w.order) > 0 {
		return w.order[len(w.order)-1]
	}
	return ""
}

// rawConfigOption finds one advertised option by ID.
func rawConfigOption(options []acpsdk.SessionConfigOption, optionID string) (acpsdk.SessionConfigOption, bool) {
	for _, option := range options {
		switch {
		case option.Select != nil && string(option.Select.Id) == optionID:
			return option, true
		case option.Boolean != nil && string(option.Boolean.Id) == optionID:
			return option, true
		}
	}
	return acpsdk.SessionConfigOption{}, false
}

// configOptionsFromACP converts the protocol's option union into the UI's
// flattened shape. Options the client does not understand are skipped.
func configOptionsFromACP(options []acpsdk.SessionConfigOption) []ConfigOption {
	out := make([]ConfigOption, 0, len(options))
	for _, raw := range options {
		option, ok := configOptionFromACP(raw)
		if !ok {
			continue
		}
		out = append(out, option)
	}
	return out
}

func configOptionFromACP(raw acpsdk.SessionConfigOption) (ConfigOption, bool) {
	switch {
	case raw.Select != nil:
		sel := raw.Select
		option := ConfigOption{
			ID:      string(sel.Id),
			Name:    sel.Name,
			Current: string(sel.CurrentValue),
		}
		if sel.Description != nil {
			option.Description = *sel.Description
		}
		if sel.Category != nil {
			option.Category = string(*sel.Category)
		}
		if sel.Options.Ungrouped != nil {
			for _, value := range *sel.Options.Ungrouped {
				option.Values = append(option.Values, configValueFromACP(value))
			}
		}
		if sel.Options.Grouped != nil {
			for _, group := range *sel.Options.Grouped {
				converted := ConfigOptionGroup{Name: group.Name}
				for _, value := range group.Options {
					converted.Values = append(converted.Values, configValueFromACP(value))
				}
				option.Groups = append(option.Groups, converted)
			}
		}
		return option, true
	case raw.Boolean != nil:
		boolean := raw.Boolean
		option := ConfigOption{
			ID:      string(boolean.Id),
			Name:    boolean.Name,
			Boolean: true,
			Current: strconv.FormatBool(boolean.CurrentValue),
		}
		if boolean.Description != nil {
			option.Description = *boolean.Description
		}
		if boolean.Category != nil {
			option.Category = string(*boolean.Category)
		}
		return option, true
	}
	return ConfigOption{}, false
}

func configValueFromACP(value acpsdk.SessionConfigSelectOption) ConfigOptionValue {
	out := ConfigOptionValue{Value: string(value.Value), Label: value.Name}
	if value.Description != nil {
		out.Description = *value.Description
	}
	return out
}

// modelOption picks the option the model picker should show: the agent's
// model-category option, the option literally named "model", or the first
// select option it advertised.
func modelOption(options []ConfigOption) (ConfigOption, bool) {
	var fallback *ConfigOption
	for i := range options {
		option := options[i]
		if option.Boolean {
			continue
		}
		if option.Category == string(acpsdk.SessionConfigOptionCategoryModel) || option.ID == "model" {
			return option, true
		}
		if fallback == nil {
			fallback = &options[i]
		}
	}
	if fallback != nil {
		return *fallback, true
	}
	return ConfigOption{}, false
}

// --- Authentication ---

// AuthMethods returns the authentication methods the agent advertised.
func (w *ACPWorkspace) AuthMethods() []AuthMethod {
	return append([]AuthMethod(nil), w.auth...)
}

// Authenticate runs one advertised authentication method agent-side. It may
// block for minutes while the agent completes a browser or device flow.
func (w *ACPWorkspace) Authenticate(ctx context.Context, methodID string) error {
	if methodID == "" {
		return errors.New("missing authentication method")
	}
	for _, method := range w.auth {
		if method.ID == methodID && method.Terminal {
			return fmt.Errorf("authentication method %q must run in a terminal", methodID)
		}
	}
	if _, err := w.client.Authenticate(ctx, acpsdk.AuthenticateRequest{
		MethodId: acpsdk.AuthMethodId(methodID),
	}); err != nil {
		return fmt.Errorf("authenticate: %w", err)
	}
	return nil
}

// authMethodsFromACP converts the protocol's auth method union into the UI's
// flattened shape.
func authMethodsFromACP(methods []acpsdk.AuthMethod) []AuthMethod {
	out := make([]AuthMethod, 0, len(methods))
	for _, method := range methods {
		switch {
		case method.Agent != nil:
			converted := AuthMethod{ID: string(method.Agent.Id), Name: method.Agent.Name}
			if method.Agent.Description != nil {
				converted.Description = *method.Agent.Description
			}
			out = append(out, converted)
		case method.Terminal != nil:
			converted := AuthMethod{
				ID:       string(method.Terminal.Id),
				Name:     method.Terminal.Name,
				Terminal: true,
			}
			if method.Terminal.Description != nil {
				converted.Description = *method.Terminal.Description
			}
			out = append(out, converted)
		}
	}
	return out
}

// SetCompactMode is a no-op.
func (w *ACPWorkspace) SetCompactMode(config.Scope, bool) error { return nil }

// SetConfigField persists client-local options (theme, mouse, transparency,
// notifications) and MCP server entries. Provider and model keys belong to
// the agent and are ignored here.
func (w *ACPWorkspace) SetConfigField(scope config.Scope, key string, value any) error {
	if w.store == nil {
		return nil
	}
	if !strings.HasPrefix(key, "options.") && !strings.HasPrefix(key, "mcp.") {
		return nil
	}
	return w.store.SetConfigField(scope, key, value)
}

// SetConfigFields persists client-local options and MCP server entries in one
// write. Provider and model keys belong to the agent and are dropped.
func (w *ACPWorkspace) SetConfigFields(scope config.Scope, fields map[string]any) error {
	if w.store == nil {
		return nil
	}
	kept := make(map[string]any, len(fields))
	for key, value := range fields {
		if strings.HasPrefix(key, "options.") || strings.HasPrefix(key, "mcp.") {
			kept[key] = value
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return w.store.SetConfigFields(scope, kept)
}

// RemoveConfigField deletes a client-local option or MCP server entry. Keys
// that belong to the agent are ignored.
func (w *ACPWorkspace) RemoveConfigField(scope config.Scope, key string) error {
	if w.store == nil {
		return nil
	}
	if !strings.HasPrefix(key, "options.") && !strings.HasPrefix(key, "mcp.") {
		return nil
	}
	return w.store.RemoveConfigField(scope, key)
}

// logMCPWarnings reports servers that were configured but not sent. It is one
// line per server per session so a user can see why a server is missing.
func (w *ACPWorkspace) logMCPWarnings(warnings []string) {
	for _, warning := range warnings {
		slog.Warn("ACP: MCP server not sent", "detail", warning)
	}
}

// emitMCPWarnings surfaces the skipped-server warnings as transcript notices
// for the started session, in addition to the log lines.
func (w *ACPWorkspace) emitMCPWarnings(sessionID string, warnings []string) {
	for _, warning := range warnings {
		w.emitWarning(sessionID, warning, true)
	}
}

// --- Project lifecycle ---

// ProjectNeedsInitialization always reports false.
func (w *ACPWorkspace) ProjectNeedsInitialization() (bool, error) { return false, nil }

// MarkProjectInitialized is a no-op.
func (w *ACPWorkspace) MarkProjectInitialized() error { return nil }

// InitializePrompt returns an empty prompt.
func (w *ACPWorkspace) InitializePrompt() (string, error) { return "", nil }

// --- MCP ---

// MCPSetServerConfigDisabled persists the server's disabled flag. Servers are
// read at session/new, so the change applies to the next session, not the
// running one.
func (w *ACPWorkspace) MCPSetServerConfigDisabled(_ context.Context, name string, disabled bool) error {
	if w.store == nil {
		return ErrACPUnsupported
	}
	return w.store.SetMCPServerDisabledConfig(config.ScopeGlobal, name, disabled)
}

// --- Events ---

// Subscribe forwards agent updates to the TUI until the workspace shuts down.
func (w *ACPWorkspace) Subscribe(program *tea.Program) {
	for {
		select {
		case <-w.ctx.Done():
			return
		case msg := <-w.events:
			if msg != nil {
				program.Send(msg)
			}
		}
	}
}

// Shutdown stops the agent subprocess.
func (w *ACPWorkspace) Shutdown() {
	w.closeOnce.Do(func() {
		w.cancel()
		w.cancelAllElicitations()
		w.shutdownSideband()
		_ = w.client.Close()
		if w.cacheDone != nil {
			// The cache goroutine flushes dirty sessions on cancellation.
			// Wait briefly so the last turn is on disk before the process
			// exits, but never hang shutdown on a slow disk.
			select {
			case <-w.cacheDone:
			case <-time.After(2 * time.Second):
			}
		}
		// Give up every per-session write lock so another frontend can take
		// over immediately. Lock files themselves stay behind.
		w.releaseCacheLocks()
	})
}

// --- ACP update pump ---

// pump consumes session updates for one session and folds them into messages.
func (w *ACPWorkspace) pump(sessionID string) {
	io := w.sessionIOClient()
	if io == nil {
		return
	}
	ch, err := io.Subscribe(acpsdk.SessionId(sessionID))
	if err != nil {
		return
	}
	for {
		select {
		case <-w.ctx.Done():
			return
		case update, ok := <-ch:
			if !ok {
				return
			}
			w.applyUpdate(sessionID, update, true)
		}
	}
}

// applyUpdate translates one ACP session update into domain messages. When
// emit is false the update is folded in silently, which is how a replayed
// transcript is applied before the UI reads it as a snapshot.
func (w *ACPWorkspace) applyUpdate(sessionID string, u acpsdk.SessionUpdate, emit bool) {
	w.noteTurnActivity(sessionID)
	switch {
	case u.AgentMessageChunk != nil:
		w.appendTurnItem(sessionID, ItemAssistantChunk, messageIDKey(u.AgentMessageChunk.MessageId), rawUpdatePayload(u))
		w.applyAgentChunk(sessionID, u.AgentMessageChunk.Content, false, emit)
	case u.AgentThoughtChunk != nil:
		w.appendTurnItem(sessionID, ItemThoughtChunk, messageIDKey(u.AgentThoughtChunk.MessageId), rawUpdatePayload(u))
		w.applyAgentChunk(sessionID, u.AgentThoughtChunk.Content, true, emit)
	case u.UserMessageChunk != nil:
		// Live prompts are rendered locally, so only replay rebuilds them.
		// w.replay is cleared once the replayed transcript is applied; a
		// live echo afterwards must not duplicate the prompt. User chunks
		// are projection-only during replay, not turn items, so a live
		// prompt and its replayed echo produce the same item set.
		if w.isReplaying(sessionID) {
			w.applyReplayUserChunk(sessionID, u.UserMessageChunk.Content, messageIDKey(u.UserMessageChunk.MessageId), emit)
		}
	case u.ToolCall != nil:
		w.upsertTurnItem(sessionID, ItemToolCall, string(u.ToolCall.ToolCallId), rawUpdatePayload(u))
		w.applyToolCall(sessionID, u.ToolCall, emit)
	case u.ToolCallUpdate != nil:
		w.upsertTurnItem(sessionID, ItemToolCall, string(u.ToolCallUpdate.ToolCallId), rawUpdatePayload(u))
		w.applyToolCallUpdate(sessionID, u.ToolCallUpdate, emit)
	case u.AvailableCommandsUpdate != nil:
		w.upsertTurnItem(sessionID, ItemCommands, "", rawUpdatePayload(u))
		w.applyAvailableCommands(sessionID, u.AvailableCommandsUpdate.AvailableCommands, emit)
	case u.ConfigOptionUpdate != nil:
		w.upsertTurnItem(sessionID, ItemConfigOption, "", rawUpdatePayload(u))
		w.applyConfigOptionsWithEmit(sessionID, u.ConfigOptionUpdate.ConfigOptions, emit)
	case u.CurrentModeUpdate != nil:
		// Current mode is not one of the turn-item kinds, but it must not
		// vanish from the fold: keep it as an unknown item and apply the
		// mode projection as before.
		w.recordUnknownUpdate(sessionID, "current_mode_update", u)
		w.mu.Lock()
		w.modes[sessionID] = string(u.CurrentModeUpdate.CurrentModeId)
		w.mu.Unlock()
	case u.SessionInfoUpdate != nil:
		w.upsertTurnItem(sessionID, ItemSessionInfo, "", rawUpdatePayload(u))
		w.applySessionInfo(sessionID, u.SessionInfoUpdate, emit)
	case u.Plan != nil:
		w.upsertTurnItem(sessionID, ItemPlan, "", rawUpdatePayload(u))
		w.applyPlan(sessionID, u.Plan.Entries, emit)
	case u.PlanUpdate != nil:
		w.upsertTurnItem(sessionID, ItemPlan, planUpdatePlanID(u.PlanUpdate), rawUpdatePayload(u))
		w.applyPlanUpdate(sessionID, u.PlanUpdate, emit)
	case u.PlanRemoved != nil:
		w.upsertTurnItem(sessionID, ItemPlan, string(u.PlanRemoved.PlanId), rawUpdatePayload(u))
	case u.CompactionUpdate != nil:
		w.upsertTurnItem(sessionID, ItemCompaction, string(u.CompactionUpdate.CompactionId), rawUpdatePayload(u))
		w.applyCompactionUpdate(sessionID, u.CompactionUpdate, emit)
	case u.CompactionSummaryChunk != nil:
		w.upsertTurnItem(sessionID, ItemCompaction, string(u.CompactionSummaryChunk.CompactionId), rawUpdatePayload(u))
		w.applyCompactionSummaryChunk(sessionID, u.CompactionSummaryChunk, emit)
	case u.UsageUpdate != nil:
		w.upsertTurnItem(sessionID, ItemUsage, "", rawUpdatePayload(u))
		w.applyUsage(sessionID, u.UsageUpdate, emit)
	case u.SubagentUpdate != nil:
		w.upsertTurnItem(sessionID, ItemSubagent, string(u.SubagentUpdate.SessionId), rawUpdatePayload(u))
		w.applySubagentUpdate(sessionID, u.SubagentUpdate, emit)
	default:
		w.recordUnknownUpdate(sessionID, unknownUpdateVariant(u), u)
	}
}

// messageIDKey returns an optional ACP messageId pointer as a string key.
func messageIDKey(id *acpsdk.MessageId) string {
	if id == nil {
		return ""
	}
	return string(*id)
}

// applySessionInfo folds a session_info_update into the local session: the
// agent owns the title and the last-activity timestamp.
func (w *ACPWorkspace) applySessionInfo(sessionID string, update *acpsdk.SessionSessionInfoUpdate, emit bool) {
	w.mu.Lock()
	sess, ok := w.sessions[sessionID]
	if !ok {
		w.mu.Unlock()
		return
	}
	// A local rename wins over the title the agent reports.
	if w.titleOverride[sessionID] == "" {
		if title, set := update.Title.Value(); set {
			sess.Title = title
		} else if update.Title.IsNull() {
			sess.Title = ""
		}
	}
	if raw, set := update.UpdatedAt.Value(); set {
		if ts, parsed := parseSessionTimestamp(&raw); parsed {
			sess.UpdatedAt = ts
			if sess.CreatedAt == 0 {
				sess.CreatedAt = ts
			}
		}
	}
	w.sessions[sessionID] = sess
	if !w.replay[sessionID] && !w.isHiddenLocked(sessionID) {
		fields := w.acpSessionFields[sessionID]
		title, set := update.Title.Value()
		switch {
		case set:
			fields.title = title
			fields.hasTitle = true
		case update.Title.IsNull():
			fields.title = ""
			fields.hasTitle = false
		}
		if raw, ok := update.UpdatedAt.Value(); ok {
			if ts, parsed := parseSessionTimestamp(&raw); parsed {
				fields.updatedAt = ts
				if fields.createdAt == 0 {
					fields.createdAt = ts
				}
			}
		}
		if w.acpSessionFields == nil {
			w.acpSessionFields = make(map[string]acpSessionFields)
		}
		w.acpSessionFields[sessionID] = fields
	}
	w.mu.Unlock()
	if emit {
		w.emit(pubsub.Event[session.Session]{Type: pubsub.UpdatedEvent, Payload: sess})
	}
}

// Commands returns the commands advertised for a session, merging ACP
// available_commands_update entries with sideband commands without duplicates.
func (w *ACPWorkspace) Commands(sessionID string) []AgentCommand {
	w.mu.Lock()
	acp := append([]AgentCommand(nil), w.commands[sessionID]...)
	w.mu.Unlock()
	sideband := w.SidebandCommands(sessionID)
	return mergeCommands(acp, sideband)
}

// applyAvailableCommands stores one complete command list. The update is a
// replacement, not a merge: the agent always sends the resulting set.
func (w *ACPWorkspace) applyAvailableCommands(sessionID string, cmds []acpsdk.AvailableCommand, emit bool) {
	list := commandsFromACP(cmds)
	w.mu.Lock()
	if w.commands == nil {
		w.commands = make(map[string][]AgentCommand)
	}
	w.commands[sessionID] = list
	w.mu.Unlock()
	if emit {
		w.emit(CommandsUpdate{SessionID: sessionID})
	}
}

// contentText extracts the text of a content block.
func contentText(block acpsdk.ContentBlock) string {
	if block.Text != nil {
		return block.Text.Text
	}
	return ""
}

// contentImage decodes the payload of an image content block. Agents send
// images base64-encoded, either padded or raw, so both forms are accepted.
// Undecodable data is dropped with a user-visible warning instead of failing
// the turn.
func (w *ACPWorkspace) contentImage(sessionID string, block acpsdk.ContentBlock, emit bool) (message.BinaryContent, bool) {
	if block.Image == nil || block.Image.Data == "" {
		return message.BinaryContent{}, false
	}
	data, err := base64.StdEncoding.DecodeString(block.Image.Data)
	if err != nil {
		data, err = base64.RawStdEncoding.DecodeString(block.Image.Data)
	}
	if err != nil {
		slog.Warn("ACP: dropping undecodable image content",
			"mime", block.Image.MimeType, "error", err)
		if emit {
			w.undecodableImageWarnOnce.Do(func() {
				w.emitWarning(sessionID, "The agent sent an image that could not be decoded; it was not shown.", false)
			})
		}
		return message.BinaryContent{}, false
	}
	if len(data) == 0 {
		return message.BinaryContent{}, false
	}
	return message.BinaryContent{
		Path:     "",
		MIMEType: block.Image.MimeType,
		Data:     data,
	}, true
}

// applyAgentChunk folds one streamed agent content block into the message
// being streamed. Text and image blocks share the same message, so an agent
// that sends an image before its explanation keeps both.
func (w *ACPWorkspace) applyAgentChunk(sessionID string, block acpsdk.ContentBlock, reasoning bool, emit bool) {
	if text := contentText(block); text != "" {
		// A live sideband draft for this block is reconciled with the
		// committed ACP chunk instead of appending a second copy. Replay
		// updates (emit=false) never reconcile live state.
		if !emit || !w.reconcileSidebandText(sessionID, reasoning, text, emit) {
			w.appendText(sessionID, message.Assistant, text, reasoning, emit)
		}
	}
	if reasoning {
		// Reasoning is text-only; an image in a thought chunk has no
		// sensible rendering, so it is ignored.
		return
	}
	if image, ok := w.contentImage(sessionID, block, emit); ok {
		w.appendImage(sessionID, message.Assistant, image, emit)
	}
}

// applyReplayUserChunk rebuilds one replayed user content block. messageID is
// the optional agent-native message ID carried by user_message_chunk; when
// present it becomes the stored internal message ID so sideband cut anchors
// match DSH user/message events.
func (w *ACPWorkspace) applyReplayUserChunk(sessionID string, block acpsdk.ContentBlock, messageID string, emit bool) {
	if text := contentText(block); text != "" {
		w.appendReplayUser(sessionID, text, messageID, emit)
	}
	if image, ok := w.contentImage(sessionID, block, emit); ok {
		w.appendReplayImage(sessionID, image, emit)
	}
}

// appendImage attaches an image part to the last message with the given
// role, creating it during replay when the transcript has none yet.
func (w *ACPWorkspace) appendImage(sessionID string, role message.MessageRole, image message.BinaryContent, emit bool) {
	w.mu.Lock()
	var idx int
	created := false
	switch role {
	case message.Assistant:
		idx = w.lastAssistantLocked(sessionID)
		// An image streamed after tool activity belongs to a new assistant
		// message, for the same reason text does: the projection renders
		// an assistant item before its own tool cards.
		if idx >= 0 && assistantHasToolActivity(&w.messages[sessionID][idx]) {
			idx = w.newAssistantLocked(sessionID)
			created = true
		}
	case message.User:
		idx = w.lastUserLocked(sessionID)
	default:
		w.mu.Unlock()
		return
	}
	if idx < 0 && w.replay[sessionID] {
		w.messages[sessionID] = append(w.messages[sessionID], message.Message{
			ID:        w.nextID("msg"),
			Role:      role,
			SessionID: sessionID,
			CreatedAt: time.Now().Unix(),
		})
		idx = len(w.messages[sessionID]) - 1
		created = true
	}
	if idx < 0 {
		w.mu.Unlock()
		return
	}
	msg := &w.messages[sessionID][idx]
	if role == message.Assistant {
		// An assistant image is answer content, so it closes the
		// thought block that preceded it.
		msg.FinishThinking()
	}
	msg.Parts = append(msg.Parts, image)
	msg.UpdatedAt = time.Now().Unix()
	snapshot := *msg
	w.mu.Unlock()
	w.markTranscriptDirty(sessionID)
	w.emitStreamedMessage(sessionID, snapshot, created, emit)
}

// lastUserLocked returns the index of the most recent user message.
func (w *ACPWorkspace) lastUserLocked(sessionID string) int {
	msgs := w.messages[sessionID]
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == message.User {
			return i
		}
	}
	return -1
}

// lastAssistantLocked returns the index of the assistant message being
// streamed. When turns are active, updates target the oldest active turn's
// assistant message, which keeps concurrent native-queued turns from folding
// into the newest message. With no active turn (replay) it falls back to the
// last assistant message.
func (w *ACPWorkspace) lastAssistantLocked(sessionID string) int {
	msgs := w.messages[sessionID]
	if active := w.activeTurns[sessionID]; len(active) > 0 {
		target := active[0].assistantID
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == message.Assistant && msgs[i].ID == target {
				return i
			}
		}
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == message.Assistant {
			return i
		}
	}
	return -1
}

// assistantHasToolActivity reports whether msg already carries a tool call or
// result. A content chunk that arrives afterwards starts a new assistant
// message, because the projection renders an assistant item before the tool
// items of the same message: without the split, post-tool text (the model's
// conclusion) would render above the tool cards.
func assistantHasToolActivity(msg *message.Message) bool {
	for _, part := range msg.Parts {
		switch part.(type) {
		case message.ToolCall, message.ToolResult:
			return true
		}
	}
	return false
}

// newAssistantLocked appends a fresh assistant message and returns its index.
// When a turn is active, the split message becomes that turn's target so its
// post-tool conclusion keeps streaming into the right place. The caller must
// hold w.mu.
func (w *ACPWorkspace) newAssistantLocked(sessionID string) int {
	msg := message.Message{
		ID:        w.nextID("msg"),
		Role:      message.Assistant,
		SessionID: sessionID,
		CreatedAt: time.Now().Unix(),
	}
	// A post-tool split inherits the metadata of the turn's streaming
	// assistant message so every assistant message in the turn carries the
	// same model/agent identity.
	if active := w.activeTurns[sessionID]; len(active) > 0 {
		for i := range w.messages[sessionID] {
			source := &w.messages[sessionID][i]
			if source.Role != message.Assistant || source.ID != active[0].assistantID {
				continue
			}
			msg.Model = source.Model
			msg.ModelName = source.ModelName
			msg.Provider = source.Provider
			break
		}
	}
	w.messages[sessionID] = append(w.messages[sessionID], msg)
	idx := len(w.messages[sessionID]) - 1
	if active := w.activeTurns[sessionID]; len(active) > 0 {
		active[0].assistantID = w.messages[sessionID][idx].ID
	}
	return idx
}

// emitStreamedMessage publishes a message a chunk was folded into. A message
// created mid-turn needs a CreatedEvent so the UI appends it at the end of
// the transcript, after the tool cards of the previous message.
func (w *ACPWorkspace) emitStreamedMessage(sessionID string, snapshot message.Message, created, emit bool) {
	if !emit {
		return
	}
	eventType := pubsub.UpdatedEvent
	if created {
		eventType = pubsub.CreatedEvent
	}
	w.emit(pubsub.Event[message.Message]{Type: eventType, Payload: snapshot})
}

// assistantWithToolCallLocked returns the index of the assistant message that
// owns toolCallID, newest first, or -1 when no message carries it. A late
// tool_call_update must land on the message with the call, never on a newer
// conclusion message that was split off after the tools finished.
func (w *ACPWorkspace) assistantWithToolCallLocked(sessionID, toolCallID string) int {
	msgs := w.messages[sessionID]
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != message.Assistant {
			continue
		}
		for _, part := range msgs[i].Parts {
			if tc, ok := part.(message.ToolCall); ok && tc.ID == toolCallID {
				return i
			}
		}
	}
	return -1
}

// appendTextToMessage appends text to the message's reasoning or answer
// part, creating the part when absent. Callers hold w.mu.
func appendTextToMessage(msg *message.Message, text string, reasoning bool) {
	for i, part := range msg.Parts {
		if reasoning {
			if rc, ok := part.(message.ReasoningContent); ok {
				rc.Thinking += text
				msg.Parts[i] = rc
				return
			}
		} else if tc, ok := part.(message.TextContent); ok {
			tc.Text += text
			msg.Parts[i] = tc
			return
		}
	}
	if reasoning {
		msg.Parts = append(msg.Parts, message.ReasoningContent{Thinking: text, StartedAt: time.Now().Unix()})
	} else {
		msg.Parts = append(msg.Parts, message.TextContent{Text: text})
	}
}

func (w *ACPWorkspace) appendText(sessionID string, role message.MessageRole, text string, reasoning bool, emit bool) {
	w.mu.Lock()
	var idx int
	created := false
	if role == message.Assistant {
		idx = w.lastAssistantLocked(sessionID)
		// Text or reasoning streamed after tool activity starts a new
		// assistant message, so the projection keeps the preamble above
		// the tool cards and renders the conclusion below them.
		if idx >= 0 && assistantHasToolActivity(&w.messages[sessionID][idx]) {
			idx = w.newAssistantLocked(sessionID)
			created = true
		}
	}
	if idx < 0 && w.replay[sessionID] {
		idx = w.newAssistantLocked(sessionID)
		created = true
	}
	if idx < 0 {
		w.mu.Unlock()
		return
	}
	msg := &w.messages[sessionID][idx]
	if !reasoning {
		// The first answer text closes the thought block. Stamping
		// FinishedAt here (and not in the UI) is what keeps the
		// "Thought for Xs" footer stable instead of it recomputing
		// time.Now() on every render.
		msg.FinishThinking()
	}
	appendTextToMessage(msg, text, reasoning)
	msg.UpdatedAt = time.Now().Unix()
	snapshot := *msg
	w.mu.Unlock()
	w.markTranscriptDirty(sessionID)
	w.emitStreamedMessage(sessionID, snapshot, created, emit)
}

func (w *ACPWorkspace) applyToolCall(sessionID string, call *acpsdk.SessionUpdateToolCall, emit bool) {
	// A tool call may report a file change even when there is no assistant
	// message to attach it to, so record it before looking for one. Replayed
	// updates (emit=false) are not live changes: session/load has no
	// tool-call history and the modified-file list must stay empty.
	filesChanged := emit && w.recordToolCallFiles(sessionID, call.Kind, call.Locations, call.Content)

	name := ""
	if call.Name != nil {
		name = *call.Name
	}
	if name == "" {
		name = call.Title
	}
	w.mu.Lock()
	// A new call attaches to the message currently streaming. That is the
	// split conclusion message when the agent starts another tool after
	// some text, and the call belongs after that text.
	idx := w.lastAssistantLocked(sessionID)
	if idx < 0 {
		w.mu.Unlock()
		if filesChanged {
			w.emitFileChanges(sessionID)
		}
		return
	}
	msg := &w.messages[sessionID][idx]
	// A tool call ends the thought block that led to it.
	msg.FinishThinking()
	msg.Parts = append(msg.Parts, message.ToolCall{
		ID:          string(call.ToolCallId),
		Name:        name,
		Input:       string(call.RawInput),
		StartedAtMs: time.Now().UnixMilli(),
	})
	msg.UpdatedAt = time.Now().Unix()
	snapshot := *msg
	w.mu.Unlock()
	w.markTranscriptDirty(sessionID)
	if emit {
		w.emit(pubsub.Event[message.Message]{Type: pubsub.UpdatedEvent, Payload: snapshot})
	}
	if filesChanged {
		w.emitFileChanges(sessionID)
	}
}

// toolCallContentText folds standard tool_call_update content blocks into
// result text. Text blocks keep their order and are joined with newlines;
// images, audio, resources, terminals and diffs become compact text markers
// so they are visible without crashing the fold. Diff paths are always kept.
func toolCallContentText(content []acpsdk.ToolCallContent) string {
	parts := make([]string, 0, len(content))
	for _, item := range content {
		switch {
		case item.Content != nil:
			parts = append(parts, contentBlockText(item.Content.Content)...)
		case item.Diff != nil:
			if path := strings.TrimSpace(item.Diff.Path); path != "" {
				parts = append(parts, "diff: "+path)
			}
		case item.Terminal != nil:
			if id := strings.TrimSpace(string(item.Terminal.TerminalId)); id != "" {
				parts = append(parts, "terminal: "+id)
			}
		case item.Session != nil:
			if id := strings.TrimSpace(string(item.Session.SessionId)); id != "" {
				parts = append(parts, "session: "+id)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// contentBlockText renders one standard content block as result text. Empty
// blocks produce nothing; non-text blocks use the same square-bracket
// placeholders the tool result renderer uses for media.
func contentBlockText(block acpsdk.ContentBlock) []string {
	switch {
	case block.Text != nil:
		if block.Text.Text == "" {
			return nil
		}
		return []string{block.Text.Text}
	case block.Image != nil:
		if mime := strings.TrimSpace(block.Image.MimeType); mime != "" {
			return []string{"[Image: " + mime + "]"}
		}
		return []string{"[Image]"}
	case block.Audio != nil:
		if mime := strings.TrimSpace(block.Audio.MimeType); mime != "" {
			return []string{"[Audio: " + mime + "]"}
		}
		return []string{"[Audio]"}
	case block.ResourceLink != nil:
		link := block.ResourceLink
		switch {
		case link.Name != "" && link.Uri != "":
			return []string{link.Name + " (" + link.Uri + ")"}
		case link.Uri != "":
			return []string{link.Uri}
		case link.Name != "":
			return []string{link.Name}
		}
	case block.Resource != nil:
		switch {
		case block.Resource.Resource.TextResourceContents != nil:
			if text := block.Resource.Resource.TextResourceContents.Text; text != "" {
				return []string{text}
			}
		case block.Resource.Resource.BlobResourceContents != nil:
			blob := block.Resource.Resource.BlobResourceContents
			if blob.MimeType != nil {
				if mime := strings.TrimSpace(*blob.MimeType); mime != "" {
					return []string{"[Resource: " + mime + "]"}
				}
			}
			return []string{"[Resource]"}
		}
	}
	return nil
}

// toolCallUpdateOutput extracts the result text carried by one update. An
// explicit RawOutput wins when present; otherwise standard content blocks are
// folded into text. A status-less update that carries output is also treated
// as final for older agents that never send a terminal status.
func toolCallUpdateOutput(update *acpsdk.SessionToolCallUpdate) (string, bool) {
	if raw, ok := update.RawOutput.Value(); ok && len(raw) > 0 {
		return string(raw), true
	}
	content, ok := update.Content.Value()
	if !ok {
		return "", false
	}
	text := toolCallContentText(content)
	if text == "" {
		return "", false
	}
	return text, true
}

// toolCallUpdateStatus reads the optional status patch, treating an empty
// string as unset.
func toolCallUpdateStatus(update *acpsdk.SessionToolCallUpdate) (acpsdk.ToolCallStatus, bool) {
	status, ok := update.Status.Value()
	if !ok || strings.TrimSpace(string(status)) == "" {
		return "", false
	}
	return status, true
}

// isTerminalToolCallStatus reports whether a status ends a tool call.
func isTerminalToolCallStatus(status acpsdk.ToolCallStatus) bool {
	switch strings.ToLower(strings.TrimSpace(string(status))) {
	case "completed", "failed", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

// isFailedToolCallStatus reports whether a status is a failure.
func isFailedToolCallStatus(status acpsdk.ToolCallStatus) bool {
	return strings.EqualFold(strings.TrimSpace(string(status)), "failed")
}

// isCancelledToolCallStatus reports whether a status is a cancellation.
func isCancelledToolCallStatus(status acpsdk.ToolCallStatus) bool {
	switch strings.ToLower(strings.TrimSpace(string(status))) {
	case "cancelled", "canceled":
		return true
	default:
		return false
	}
}

func (w *ACPWorkspace) applyToolCallUpdate(sessionID string, update *acpsdk.SessionToolCallUpdate, emit bool) {
	if update == nil {
		return
	}
	// tool_call_update is where most agents send the diff and the final
	// locations, so fold them in before the message bookkeeping; the update
	// is still a file change when the call has no message to attach to.
	var (
		kind      acpsdk.ToolKind
		locations []acpsdk.ToolCallLocation
		content   []acpsdk.ToolCallContent
	)
	if v, ok := update.Kind.Value(); ok {
		kind = v
	}
	if v, ok := update.Locations.Value(); ok {
		locations = v
	}
	if v, ok := update.Content.Value(); ok {
		content = v
	}
	filesChanged := emit && w.recordToolCallFiles(sessionID, kind, locations, content)

	id := string(update.ToolCallId)
	output, hasOutput := toolCallUpdateOutput(update)
	status, hasStatus := toolCallUpdateStatus(update)
	terminal := hasStatus && isTerminalToolCallStatus(status)
	if !hasStatus && hasOutput {
		// Legacy agents report the final output on a status-less update.
		// Treat that as terminal so their result is not left pending.
		terminal = true
	}
	failed := hasStatus && isFailedToolCallStatus(status)
	cancelled := hasStatus && isCancelledToolCallStatus(status)

	w.mu.Lock()
	// The update belongs to the message that owns the call. A conclusion
	// message split off after the tools finished is newer, so it must not
	// collect results for calls it never made.
	idx := w.assistantWithToolCallLocked(sessionID, id)
	if idx < 0 {
		// The call was never recorded (it arrived before any assistant
		// message existed): keep folding the result into the message being
		// streamed, as before.
		idx = w.lastAssistantLocked(sessionID)
	}
	if idx < 0 {
		w.mu.Unlock()
		if filesChanged {
			w.emitFileChanges(sessionID)
		}
		return
	}
	msg := &w.messages[sessionID][idx]
	var name string
	changed := false
	resultIdx := -1
	for i, part := range msg.Parts {
		switch p := part.(type) {
		case message.ToolCall:
			if p.ID != id {
				continue
			}
			name = p.Name
			if terminal && !p.Finished {
				p.Finished = true
				msg.Parts[i] = p
				changed = true
			}
		case message.ToolResult:
			if p.ToolCallID == id && resultIdx < 0 {
				resultIdx = i
			}
		}
	}
	if name == "" {
		if v, ok := update.Name.Value(); ok && strings.TrimSpace(v) != "" {
			name = strings.TrimSpace(v)
		}
	}
	if name == "" {
		if v, ok := update.Title.Value(); ok && strings.TrimSpace(v) != "" {
			name = strings.TrimSpace(v)
		}
	}
	if resultIdx < 0 && !terminal && !hasOutput {
		// Metadata-only progress update: leave the card running without
		// creating an empty result part.
		w.mu.Unlock()
		if filesChanged {
			w.emitFileChanges(sessionID)
		}
		return
	}

	now := time.Now().UnixMilli()
	var result message.ToolResult
	if resultIdx >= 0 {
		result = msg.Parts[resultIdx].(message.ToolResult)
	}
	before := result
	if result.ToolCallID == "" {
		result.ToolCallID = id
	}
	if name != "" {
		result.Name = name
	}
	// Fold the latest output into the result even while a streaming agent
	// is still in progress, but only a terminal status (or a status-less
	// legacy update carrying output) finishes the call and stamps
	// FinishedAtMs.
	if hasOutput {
		result.Content = output
	}
	if terminal {
		if hasStatus {
			result.IsError = failed || cancelled
		}
		if cancelled && result.Content == "" {
			// message.ToolResult has no dedicated cancelled state; use the
			// existing "User cancelled" convention so the card renders as an
			// interruption instead of an empty success.
			result.Content = "User cancelled"
		}
		if result.FinishedAtMs == 0 {
			result.FinishedAtMs = now
		}
	}
	if resultIdx >= 0 {
		if result != before {
			msg.Parts[resultIdx] = result
			changed = true
		}
	} else {
		msg.Parts = append(msg.Parts, result)
		changed = true
	}
	if !changed {
		w.mu.Unlock()
		if filesChanged {
			w.emitFileChanges(sessionID)
		}
		return
	}
	msg.UpdatedAt = time.Now().Unix()
	snapshot := *msg
	w.mu.Unlock()
	w.markTranscriptDirty(sessionID)
	if emit {
		w.emit(pubsub.Event[message.Message]{Type: pubsub.UpdatedEvent, Payload: snapshot})
	}
	if filesChanged {
		w.emitFileChanges(sessionID)
	}
}

// isReplaying reports whether a session is still being rebuilt from
// session/load.
func (w *ACPWorkspace) isReplaying(sessionID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.replay[sessionID]
}

// ensureLoaded restores a session's history the first time the UI opens it,
// then keeps streaming its updates.
//
// When the agent advertises session/load, the replay is collected by the
// client and applied here in one pass: the transcript is complete when
// ListMessages returns, no live update can interleave with it, and the cache
// is deliberately ignored because the agent is the source of truth.
//
// When the agent only advertises session/resume (DSH), reattaching replays
// nothing, so the client-local transcript is loaded instead. A session with
// no cache still opens empty, exactly as before. In both cases the session is
// only marked loaded after a successful attach, so a failure is retried on
// the next call instead of leaving an empty session behind.
func (w *ACPWorkspace) ensureLoaded(ctx context.Context, sessionID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := sessionLoadTimeout()
	loadCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	io := w.sessionIOClient()
	w.mu.Lock()
	lock, ok := w.loadLocks[sessionID]
	if !ok {
		lock = &sync.Mutex{}
		w.loadLocks[sessionID] = lock
	}
	w.mu.Unlock()
	if err := lockWithContext(loadCtx, lock); err != nil {
		return loadError("waiting to load session", timeout, err)
	}
	defer lock.Unlock()

	w.mu.Lock()
	if w.loaded[sessionID] {
		w.mu.Unlock()
		return nil
	}
	resume, err := w.Resolve(ActionResume)
	if err != nil {
		resume = Strategy{Kind: StrategyOpenNew}
	}
	if resume.Kind == StrategyOpenNew {
		// The agent can neither replay history nor reattach. Warn once and
		// mark it loaded so the call is not repeated for every read; there
		// is no transcript to show.
		w.warnResumeAsNew(sessionID)
		w.loaded[sessionID] = true
		w.mu.Unlock()
		w.requestSidebandCommandsRefresh(sessionID)
		w.requestSidebandGoalRefresh(sessionID)
		w.requestSidebandSubagentsRefresh(sessionID)
		w.requestSidebandCompactionRefresh(sessionID)
		w.requestSidebandQueueRefresh(sessionID)
		w.requestSidebandPlanRefresh(sessionID)
		return nil
	}
	if io == nil {
		w.loaded[sessionID] = true
		w.mu.Unlock()
		w.requestSidebandCommandsRefresh(sessionID)
		w.requestSidebandGoalRefresh(sessionID)
		w.requestSidebandSubagentsRefresh(sessionID)
		w.requestSidebandCompactionRefresh(sessionID)
		w.requestSidebandQueueRefresh(sessionID)
		w.requestSidebandPlanRefresh(sessionID)
		return nil
	}
	w.replay[sessionID] = false
	w.mu.Unlock()

	// Per spec the server list is the complete resulting set, so an empty
	// list would strip the session's servers. Re-sending the current config
	// also means reopening a session re-applies it.
	servers, warnings, err := w.mcpServers()
	if err != nil {
		return fmt.Errorf("load session mcp servers: %w", err)
	}
	w.logMCPWarnings(warnings)

	if resume.Kind == StrategySessionResume {
		// session/resume reattaches without replaying anything (DSH
		// advertises this instead of session/load). Restore the rendered
		// transcript this frontend persisted; with no cache the session
		// stays empty.
		//
		// Ownership is decided before the read: a second frontend on the
		// same project becomes read-only for this session and still shows
		// the owner's snapshot, but never writes over it.
		req := acpsdk.ResumeSessionRequest{
			SessionId:  acpsdk.SessionId(sessionID),
			Cwd:        w.cwd,
			McpServers: servers,
		}
		req.SystemPrompt, _ = w.buildSystemPrompt(sessionID)
		resp, err := resumeSessionBounded(loadCtx, io, req)
		if err != nil {
			slog.Warn("ACP resume session failed; will retry", "error", err, "sessionId", sessionID)
			return loadError("resume session", timeout, err)
		}
		// A timeout may have raced a completed call: never apply a response
		// after the operation was abandoned.
		if err := loadCtx.Err(); err != nil {
			return loadError("resume session", timeout, err)
		}
		// Read before swapping the slice in: a periodic cache flush of the
		// in-memory transcript can then never delete the only copy first.
		w.ensureCacheWritable(sessionID)
		cached, cachedTurns, cachedItems, cachedMeta := w.cachedSnapshot(sessionID)
		cacheNative := cachedMeta.MessageIDVersion >= sessioncache.CurrentMessageIDVersion
		sidebandLoaded := false
		// A cache snapshot written before agent-native message IDs were
		// tracked may contain local msg-* user IDs, which cannot anchor a
		// session cut. When the sideband is available, refresh those old
		// snapshots from the authoritative transcript so reloaded sessions
		// get DSH user/message IDs; otherwise the cache remains the fallback.
		if len(cached) == 0 || !cacheNative {
			if client := w.sidebandSessionClient(); client != nil {
				w.refreshSidebandSessionMetadataBestEffort(loadCtx, client, sessionID)
				fetchCtx, fetchCancel := context.WithTimeout(loadCtx, sidebandTranscriptRefreshTimeout)
				events, partial, cursor, fetchErr := w.fetchSidebandTranscript(fetchCtx, client, sessionID)
				fetchCancel()
				if fetchErr != nil {
					if !sidebandSessionCallQuiet(fetchErr) {
						slog.Debug("Sideband transcript unavailable; opening without history",
							"sessionId", sessionID, "error", fetchErr)
					}
				} else if w.sidebandClientActive(client) && sidebandTranscriptRenderable(events) {
					if count, ok := w.loadSidebandTranscript(sessionID, events, false); ok {
						w.setSidebandTranscriptState(sessionID, partial, cursor, count)
						sidebandLoaded = true
					}
				}
			}
		}
		if !sidebandLoaded {
			w.mu.Lock()
			w.messages[sessionID] = cached
			w.setTurnStartsLocked(sessionID, cached, cachedTurns)
			w.setItemsLocked(sessionID, cachedItems, cached)
			w.setNativeUserMessageIDsLocked(sessionID, len(cached) > 0 && cacheNative)
			delete(w.files, sessionID)
			w.loaded[sessionID] = true
			w.mu.Unlock()
		}
		w.applyConfigOptions(sessionID, resp.ConfigOptions)
		if resp.Modes != nil {
			w.mu.Lock()
			w.modes[sessionID] = string(resp.Modes.CurrentModeId)
			w.mu.Unlock()
		}
		go w.pump(sessionID)
		w.emitMCPWarnings(sessionID, warnings)
		w.requestSidebandCommandsRefresh(sessionID)
		w.requestSidebandGoalRefresh(sessionID)
		w.requestSidebandSubagentsRefresh(sessionID)
		w.requestSidebandCompactionRefresh(sessionID)
		w.requestSidebandQueueRefresh(sessionID)
		w.requestSidebandPlanRefresh(sessionID)
		return nil
	}

	_, updates, err := loadSessionBounded(loadCtx, io, acpsdk.LoadSessionRequest{
		SessionId:  acpsdk.SessionId(sessionID),
		Cwd:        w.cwd,
		McpServers: servers,
	})
	if err != nil {
		slog.Warn("ACP load session failed; will retry", "error", err, "sessionId", sessionID)
		return loadError("load session", timeout, err)
	}
	if err := loadCtx.Err(); err != nil {
		return loadError("load session", timeout, err)
	}

	// The replayed transcript is written to the cache as it is applied, so
	// take the write lock before the first update. A contended session still
	// replays for display; it just never writes.
	w.ensureCacheWritable(sessionID)

	w.mu.Lock()
	// The agent is the source of truth for a replayed transcript. Do not
	// merge the local cache into it: a stale cached turn would show up
	// twice next to the replay.
	w.messages[sessionID] = nil
	w.setNativeUserMessageIDsLocked(sessionID, true)
	delete(w.turnStartIDs, sessionID)
	w.resetItemStateLocked(sessionID)
	// The replay is the source of truth for compaction too: a stale card
	// must not survive a transcript that knows nothing about it.
	delete(w.compactions, sessionID)
	resetCompactionSourcesLocked(w, sessionID)
	// session/load replays no tool-call history, so a resumed session
	// starts with no modified files. Never reconstruct one from the cache.
	delete(w.files, sessionID)
	w.replay[sessionID] = true
	w.mu.Unlock()
	for _, update := range updates {
		w.applyUpdate(sessionID, update, false)
	}
	w.mu.Lock()
	w.replay[sessionID] = false
	delete(w.replayTurnIDs, sessionID)
	w.loaded[sessionID] = true
	w.mu.Unlock()

	go w.pump(sessionID)
	w.emitMCPWarnings(sessionID, warnings)
	w.requestSidebandCommandsRefresh(sessionID)
	w.requestSidebandGoalRefresh(sessionID)
	w.requestSidebandSubagentsRefresh(sessionID)
	w.requestSidebandCompactionRefresh(sessionID)
	w.requestSidebandQueueRefresh(sessionID)
	w.requestSidebandPlanRefresh(sessionID)
	return nil
}

// resumeSessionBounded runs session/resume off the caller goroutine so a hung
// transport cannot outlive the load deadline, even if the implementation
// ignores its context. The worker writes to a buffered channel exactly once.
func resumeSessionBounded(ctx context.Context, io acpSessionIO, req acpsdk.ResumeSessionRequest) (acpsdk.ResumeSessionResponse, error) {
	type result struct {
		resp acpsdk.ResumeSessionResponse
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		resp, err := io.ResumeSession(ctx, req)
		ch <- result{resp: resp, err: err}
	}()
	select {
	case r := <-ch:
		return r.resp, r.err
	case <-ctx.Done():
		return acpsdk.ResumeSessionResponse{}, ctx.Err()
	}
}

// loadSessionBounded is resumeSessionBounded for session/load.
func loadSessionBounded(ctx context.Context, io acpSessionIO, req acpsdk.LoadSessionRequest) (acpsdk.LoadSessionResponse, []acpsdk.SessionUpdate, error) {
	type result struct {
		resp    acpsdk.LoadSessionResponse
		updates []acpsdk.SessionUpdate
		err     error
	}
	ch := make(chan result, 1)
	go func() {
		resp, updates, err := io.LoadSessionReplay(ctx, req)
		ch <- result{resp: resp, updates: updates, err: err}
	}()
	select {
	case r := <-ch:
		return r.resp, r.updates, r.err
	case <-ctx.Done():
		return acpsdk.LoadSessionResponse{}, nil, ctx.Err()
	}
}

// loadError adds the timeout/wrap context to a session load failure.
func loadError(action string, timeout time.Duration, err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s timed out after %s: %w", action, timeout, err)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s canceled: %w", action, err)
	default:
		return fmt.Errorf("%s: %w", action, err)
	}
}

// lockWithContext acquires mu without blocking past ctx. It polls TryLock so
// a caller whose load times out is not pinned behind another hung load.
func lockWithContext(ctx context.Context, mu *sync.Mutex) error {
	for {
		if mu.TryLock() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Millisecond):
		}
	}
}

// mergeAgentSessions folds the agent's session list into the local cache. It
// updates sessions that are already known, because the agent owns the title
// and the last-activity timestamp; skipping them is what kept every row at
// "New Session" with no timestamp.
func (w *ACPWorkspace) mergeAgentSessions(ctx context.Context) error {
	if !w.caps.ListSessions {
		return nil
	}
	io := w.sessionIOClient()
	if io == nil {
		return nil
	}
	resp, err := io.ListSessions(ctx, acpsdk.ListSessionsRequest{})
	if err != nil {
		slog.Warn("ACP list sessions failed", "error", err)
		return fmt.Errorf("list sessions: %w", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, info := range resp.Sessions {
		id := string(info.SessionId)
		if w.isHiddenLocked(id) {
			continue
		}
		if !w.sessionInWorkspace(info) {
			continue
		}
		sess, known := w.sessions[id]
		if !known {
			// The agent may report neither a title nor a timestamp. Leave
			// both zero rather than stamping "now": the UI hides a missing
			// time, while a fabricated one would claim the session was just
			// used.
			sess = session.Session{ID: id}
		}
		merged := w.mergeAgentSessionInfo(sess, info)
		w.sessions[id] = merged
		w.addSessionOrderLocked(id)
		w.noteACPSessionInfoLocked(id, info)
	}
	return nil
}

// noteACPSessionInfoLocked records the fields ACP reported for a session so
// asynchronous sideband list refreshes keep ACP authoritative. Callers must
// hold w.mu.
func (w *ACPWorkspace) noteACPSessionInfoLocked(id string, info acpsdk.SessionInfo) {
	if w.acpSessionFields == nil {
		w.acpSessionFields = make(map[string]acpSessionFields)
	}
	fields := w.acpSessionFields[id]
	if title := sessionTitle(info); title != "" {
		fields.title = title
		fields.hasTitle = true
	}
	if info.Cwd != "" {
		fields.cwd = info.Cwd
	}
	if ts, ok := parseSessionTimestamp(info.UpdatedAt); ok {
		fields.updatedAt = ts
		if fields.createdAt == 0 {
			fields.createdAt = ts
		}
	}
	w.acpSessionFields[id] = fields
}

// mergeAgentSessionInfo folds the fields session/list actually reports into
// a session. Timestamps stay zero when the agent omits them.
func (w *ACPWorkspace) mergeAgentSessionInfo(sess session.Session, info acpsdk.SessionInfo) session.Session {
	if title := strings.TrimSpace(w.titleOverride[string(info.SessionId)]); title != "" {
		sess.Title = title
	} else if title := sessionTitle(info); title != "" {
		sess.Title = title
	}
	if info.Cwd != "" {
		sess.Cwd = info.Cwd
	}
	if ts, ok := parseSessionTimestamp(info.UpdatedAt); ok {
		sess.UpdatedAt = ts
		if sess.CreatedAt == 0 {
			sess.CreatedAt = ts
		}
	}
	return sess
}

// sessionInWorkspace reports whether a listed session belongs to this
// project. An agent may host sessions for several working directories.
func (w *ACPWorkspace) sessionInWorkspace(info acpsdk.SessionInfo) bool {
	if info.Cwd == "" || w.cwd == "" {
		return true
	}
	infoCwd, err := filepath.Abs(info.Cwd)
	if err != nil {
		return true
	}
	ownCwd, err := filepath.Abs(w.cwd)
	if err != nil {
		return true
	}
	return infoCwd == ownCwd
}

// sessionTitle returns the agent-assigned title of a listed session.
func sessionTitle(info acpsdk.SessionInfo) string {
	if info.Title == nil {
		return ""
	}
	return strings.TrimSpace(*info.Title)
}

// parseSessionTimestamp reads the ISO 8601 last-activity timestamp of a
// session and converts it to Unix seconds, the unit session.Session uses.
func parseSessionTimestamp(raw *string) (int64, bool) {
	if raw == nil {
		return 0, false
	}
	value := strings.TrimSpace(*raw)
	if value == "" {
		return 0, false
	}
	ts, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return 0, false
	}
	return ts.Unix(), true
}

// appendReplayUser rebuilds one user message and the assistant message that
// answers it while replaying session history. preferredID is the optional
// agent-native message ID; it is preserved as the stored message ID unless it
// collides with an existing local message or tool ID, in which case a local
// ID is allocated. A missing or rejected preferred ID marks the session's
// cached user IDs as non-native so the next sideband load refetches them.
func (w *ACPWorkspace) appendReplayUser(sessionID, text, preferredID string, emit bool) {
	if text == "" {
		return
	}
	now := time.Now().Unix()
	w.mu.Lock()
	userID, native := w.replayMessageIDLocked(sessionID, preferredID)
	if !native {
		w.setNativeUserMessageIDsLocked(sessionID, false)
	}
	user := message.Message{
		ID:        userID,
		Role:      message.User,
		SessionID: sessionID,
		Parts:     []message.ContentPart{message.TextContent{Text: text}},
		CreatedAt: now,
	}
	assistant := message.Message{
		ID:        w.nextUniqueMessageIDLocked(sessionID),
		Role:      message.Assistant,
		SessionID: sessionID,
		CreatedAt: now,
	}
	if w.replayTurnIDs == nil {
		w.replayTurnIDs = make(map[string]string)
	}
	w.replayTurnIDs[sessionID] = w.nextItemTurnIDLocked(sessionID)
	w.messages[sessionID] = append(w.messages[sessionID], user, assistant)
	w.recordTurnStartLocked(sessionID, user.ID)
	w.mu.Unlock()
	w.markTranscriptDirty(sessionID)
	if emit {
		w.emit(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: user})
		w.emit(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: assistant})
	}
}

// replayMessageIDLocked returns preferredID when it is non-empty and unused in
// the session's messages and tool IDs, otherwise allocates a fresh local ID.
// The bool reports whether preferredID was preserved. Callers hold w.mu.
func (w *ACPWorkspace) replayMessageIDLocked(sessionID, preferredID string) (string, bool) {
	preferredID = strings.TrimSpace(preferredID)
	if preferredID != "" && !w.messageIDInUseLocked(sessionID, preferredID) {
		return preferredID, true
	}
	return w.nextUniqueMessageIDLocked(sessionID), false
}

// nextUniqueMessageIDLocked allocates a local message ID that does not collide
// with an existing message or tool ID in sessionID. Callers hold w.mu.
func (w *ACPWorkspace) nextUniqueMessageIDLocked(sessionID string) string {
	for {
		id := w.nextID("msg")
		if !w.messageIDInUseLocked(sessionID, id) {
			return id
		}
	}
}

// messageIDInUseLocked reports whether id is already used by a message or by
// a tool call/result in sessionID. Callers hold w.mu.
func (w *ACPWorkspace) messageIDInUseLocked(sessionID, id string) bool {
	if id == "" {
		return false
	}
	for _, existing := range w.messages[sessionID] {
		if existing.ID == id {
			return true
		}
		for _, part := range existing.Parts {
			switch p := part.(type) {
			case message.ToolCall:
				if p.ID == id {
					return true
				}
			case message.ToolResult:
				if p.ToolCallID == id {
					return true
				}
			}
		}
	}
	return false
}

// setNativeUserMessageIDsLocked records whether the session's stored user
// message IDs are all agent-native. Callers hold w.mu.
func (w *ACPWorkspace) setNativeUserMessageIDsLocked(sessionID string, native bool) {
	if sessionID == "" {
		return
	}
	if w.nativeUserMessageIDs == nil {
		w.nativeUserMessageIDs = make(map[string]bool)
	}
	w.nativeUserMessageIDs[sessionID] = native
}

// userMessageIDsNativeLocked reports whether the session's stored user
// message IDs are all agent-native. Callers hold w.mu.
func (w *ACPWorkspace) userMessageIDsNativeLocked(sessionID string) bool {
	return w.nativeUserMessageIDs != nil && w.nativeUserMessageIDs[sessionID]
}

// appendReplayImage rebuilds an image part on the replayed user prompt. The
// image block can arrive before or after its text block, so it attaches to
// the most recent user message instead of opening a new turn.
func (w *ACPWorkspace) appendReplayImage(sessionID string, image message.BinaryContent, emit bool) {
	w.appendImage(sessionID, message.User, image, emit)
}

// permissionTimeoutFromEnv reads ACP_PERMISSION_TIMEOUT_SECONDS, defaulting
// to two minutes.
func permissionTimeoutFromEnv() time.Duration {
	if v := os.Getenv("ACP_PERMISSION_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return 2 * time.Minute
}

// Defaults for the turn watchdog and session load bound. The idle window is
// generous because a legitimately working agent can be quiet for a while;
// TurnStalled is advisory and never fails the turn.
const (
	defaultTurnIdleTimeout  = 2 * time.Minute
	defaultTurnCancelGrace  = 10 * time.Second
	defaultSessionLoadLimit = 30 * time.Second
)

// turnIdleTimeout is the idle window before TurnStalled is emitted.
func turnIdleTimeout() time.Duration {
	return durationFromEnv(defaultTurnIdleTimeout,
		"ACP_TURN_IDLE_TIMEOUT",
		"ACP_TURN_IDLE_TIMEOUT_SECONDS",
		"ACP_PROMPT_IDLE_TIMEOUT",
		"ACP_PROMPT_IDLE_TIMEOUT_SECONDS",
		"ACP_STALL_TIMEOUT",
		"ACP_STALL_TIMEOUT_SECONDS",
		"ACP_TURN_STALL_TIMEOUT_SECONDS",
		"ACP_IDLE_TIMEOUT_SECONDS",
		"ACP_TURN_IDLE_TIMEOUT_MS",
		"ACP_STALL_TIMEOUT_MS",
		"ACP_IDLE_TIMEOUT_MS",
	)
}

// turnCancelGrace is how long a cancelled prompt may take to return before
// the turn is force-retired.
func turnCancelGrace() time.Duration {
	return durationFromEnv(defaultTurnCancelGrace,
		"ACP_CANCEL_GRACE",
		"ACP_CANCEL_GRACE_SECONDS",
		"ACP_TURN_CANCEL_GRACE_SECONDS",
		"ACP_CANCEL_FORCE_TIMEOUT_SECONDS",
		"ACP_CANCEL_GRACE_MS",
	)
}

// sessionLoadTimeout bounds session/load and session/resume.
func sessionLoadTimeout() time.Duration {
	return durationFromEnv(defaultSessionLoadLimit,
		"ACP_SESSION_LOAD_TIMEOUT",
		"ACP_SESSION_LOAD_TIMEOUT_SECONDS",
		"ACP_LOAD_TIMEOUT",
		"ACP_LOAD_TIMEOUT_SECONDS",
		"ACP_RESUME_TIMEOUT_SECONDS",
		"ACP_LOAD_TIMEOUT_MS",
		"ACP_SESSION_LOAD_TIMEOUT_MS",
	)
}

// durationFromEnv reads the first positive value among names. Values may be
// Go durations ("2s", "150ms") or plain seconds ("2", "0.5").
func durationFromEnv(fallback time.Duration, names ...string) time.Duration {
	for _, name := range names {
		raw := strings.TrimSpace(os.Getenv(name))
		if raw == "" {
			continue
		}
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
		if n, err := strconv.ParseFloat(raw, 64); err == nil && n > 0 {
			if strings.HasSuffix(name, "_MS") {
				return time.Duration(n * float64(time.Millisecond))
			}
			return time.Duration(n * float64(time.Second))
		}
	}
	return fallback
}

var (
	ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	turnErrorMax = 240
)

// sanitizeTurnError turns a raw error into one readable, control-free line.
// JSON-RPC error blobs are reduced to their human message instead of being
// copied verbatim into events or the Finish part.
func sanitizeTurnError(err error) string {
	if err == nil {
		return ""
	}
	raw := strings.TrimSpace(err.Error())
	if raw == "" {
		return "request failed"
	}
	// Replace an embedded JSON error object with its extracted message.
	if start := strings.Index(raw, "{"); start >= 0 {
		if end := strings.LastIndex(raw, "}"); end > start {
			candidate := raw[start : end+1]
			var obj map[string]any
			if json.Unmarshal([]byte(candidate), &obj) == nil {
				if msg := jsonErrorMessage(obj); msg != "" {
					raw = strings.TrimSpace(raw[:start] + msg + raw[end+1:])
				} else {
					raw = strings.TrimSpace(raw[:start] + raw[end+1:])
				}
			} else if strings.Contains(candidate, ":") {
				// Unparseable JSON-looking blob: never leak it verbatim.
				raw = strings.TrimSpace(raw[:start] + raw[end+1:])
			}
		}
	}
	// SDK errors that still carry a structured message.
	if strings.TrimSpace(raw) == "" {
		var reqErr *acpsdk.RequestError
		if errors.As(err, &reqErr) && strings.TrimSpace(reqErr.Message) != "" {
			raw = reqErr.Message
		}
	}
	raw = ansiEscapeRE.ReplaceAllString(raw, "")
	raw = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case r < 0x20 || r == 0x7f:
			return -1
		default:
			return r
		}
	}, raw)
	raw = strings.Join(strings.Fields(raw), " ")
	if raw == "" {
		return "request failed"
	}
	runes := []rune(raw)
	if len(runes) > turnErrorMax {
		raw = string(runes[:turnErrorMax]) + "..."
	}
	return raw
}

// jsonErrorMessage extracts a human-readable message from a JSON error value,
// keeping nested detail text when it adds information.
func jsonErrorMessage(value any) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		var parts []string
		add := func(msg string) {
			msg = strings.TrimSpace(msg)
			if msg == "" {
				return
			}
			for _, part := range parts {
				if part == msg || strings.Contains(part, msg) {
					return
				}
			}
			parts = append(parts, msg)
		}
		for _, key := range []string{"message", "error", "detail", "details", "reason"} {
			raw, ok := v[key]
			if !ok {
				continue
			}
			if msg := jsonErrorMessage(raw); msg != "" {
				add(msg)
				break
			}
		}
		for _, key := range []string{"data", "details", "detail"} {
			raw, ok := v[key]
			if !ok {
				continue
			}
			if msg := jsonErrorMessage(raw); msg != "" {
				add(msg)
			}
		}
		return strings.Join(parts, ": ")
	}
	return ""
}

// sanitizedError carries a user-visible sanitized summary while still
// unwrapping to the raw error for errors.Is/As checks.
type sanitizedError struct {
	msg string
	err error
}

func (e *sanitizedError) Error() string { return e.msg }
func (e *sanitizedError) Unwrap() error { return e.err }

// IsACPFrontend reports whether the workspace is driven by an external ACP
// agent. Crush-local panels (LSP, MCP, skills) have no data in that mode, so
// frontends hide them instead of rendering empty sections.
func IsACPFrontend(ws Workspace) bool {
	_, ok := ws.(*ACPWorkspace)
	return ok
}
