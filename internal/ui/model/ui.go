package model

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/bang"
	"github.com/charmbracelet/crush/internal/clipboard"
	"github.com/charmbracelet/crush/internal/commands"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/fsext"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/prompthistory"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/question"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/completions"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	"github.com/charmbracelet/crush/internal/ui/logo"
	"github.com/charmbracelet/crush/internal/ui/mouse"
	"github.com/charmbracelet/crush/internal/ui/notification"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/version"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/ultraviolet/layout"
	"github.com/charmbracelet/ultraviolet/screen"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/editor"
	xstrings "github.com/charmbracelet/x/exp/strings"
)

// Compact mode breakpoints.
const (
	compactModeWidthBreakpoint  = 120
	compactModeHeightBreakpoint = 30
)

// If pasted text has more than 10 newlines, treat it as a file attachment.
const pasteLinesThreshold = 10

// If pasted text has more than 1000 columns, treat it as a file attachment.
const pasteColsThreshold = 1000

// Session details panel max height.
const sessionDetailsMaxHeight = 20

// authTimeout bounds one agent authenticate call. The agent owns the flow
// and may legitimately take minutes (browser or device authorization), but
// ACP has no cancel, so a hung request must eventually give the user their
// UI back.
const authTimeout = 5 * time.Minute

// gitBranchPollInterval is how often the workspace's checked-out branch is
// re-read. A checkout emits no event Crush can subscribe to, so the branch
// has to be polled to stay current.
const gitBranchPollInterval = 5 * time.Second

// gitBranchFetchTimeout bounds one branch read. Locally this is a file
// read; in client/server mode it is a request to the server.
const gitBranchFetchTimeout = 10 * time.Second

// TextareaMaxHeight is the maximum height of the prompt textarea.
const TextareaMaxHeight = 15

// TextareaMinHeight is the minimum height of the prompt textarea.
const TextareaMinHeight = 3

// uiFocusState represents the current focus state of the UI.
type uiFocusState uint8

// Possible uiFocusState values.
const (
	uiFocusNone uiFocusState = iota
	uiFocusEditor
	uiFocusMain
	uiFocusSidebar
	// uiFocusDock routes typing to the docked BTW panel. The main chat and
	// composer keep their normal mouse and global key behavior while the
	// dock is visible but unfocused.
	uiFocusDock
)

type uiState uint8

// Possible uiState values.
const (
	uiInitialize uiState = iota
	uiLanding
	uiChat
)

type uiInputMode uint8

const (
	uiInputModeCode uiInputMode = iota
	uiInputModePlan
)

type openEditorMsg struct {
	Text string
}

// transparencyToggledMsg reports that the user's transparent background
// toggle reached the config.
type transparencyToggledMsg struct {
	transparent bool
}

type shellResultMsg struct {
	PendingID string // ID of the pending ShellItem to update.
	Command   string
	Output    string
	ExitCode  int
}

// configOptionSetMsg reports the outcome of setting an agent config option.
type configOptionSetMsg struct {
	optionID string
	value    string
	label    string
	err      error
}

// authDoneMsg reports that an agent authentication method finished.
type authDoneMsg struct {
	methodID string
	gen      uint64
	err      error
}

// bangRun identifies a bang-mode shell command by the session it ran in.
type bangRun struct{ sessionID, command string }

// shellStreamMsg carries incremental output from a streaming shell command.
type shellStreamMsg struct {
	PendingID string
	Chunk     string
	streamCh  <-chan string // unexported; used to continue draining
}

type (
	// cancelTimerExpiredMsg is sent when the cancel timer expires.
	cancelTimerExpiredMsg struct{}
	// userCommandsLoadedMsg is sent when user commands are loaded.
	userCommandsLoadedMsg struct {
		Commands []commands.CustomCommand
		err      error
	}
	// gitBranchFailedMsg reports a failed branch poll so the user hears once
	// that the header's branch may be stale.
	gitBranchFailedMsg struct {
		err error
	}
	// sendMessageMsg is sent to send a message.
	sendMessageMsg struct {
		Content     string
		Attachments []message.Attachment
	}

	// closeDialogMsg is sent to close the current dialog.
	closeDialogMsg struct{}

	// copyChatHighlightMsg is sent to copy the current chat highlight to clipboard.
	copyChatHighlightMsg struct{}

	// sessionFilesUpdatesMsg is sent when the files for this session have been updated
	sessionFilesUpdatesMsg struct {
		sessionID    string
		sessionFiles []SessionFile
	}

	// gitBranchUpdatedMsg carries the workspace's checked-out branch. branch
	// is empty when the workspace is not a Git repository or HEAD is
	// detached.
	gitBranchUpdatedMsg struct {
		branch string
	}

	// gitBranchPollMsg is sent by the git branch poll timer.
	gitBranchPollMsg struct{}
)

// UI represents the main user interface model.
type UI struct {
	com              *common.Common
	session          *session.Session
	sessionFiles     []SessionFile
	sessionSubagents []workspace.Subagent
	sessionJobs      []workspace.BackgroundJob
	sessionGoal      *workspace.Goal

	// keeps track of read files while we don't have a session id
	sessionFileReads []string

	// initialSessionID is set when loading a specific session on startup.
	initialSessionID string
	// continueLastSession is set to continue the most recent session on startup.
	continueLastSession bool

	lastUserMessageTime int64

	// The width and height of the terminal in cells.
	width  int
	height int
	layout uiLayout

	isTransparent bool

	// mouseEnabled controls whether Bubble Tea mouse reporting is active.
	// When false, the terminal emulator (or tmux) handles text selection,
	// copy/paste, right-click, and scrolling instead of Crush.
	mouseEnabled bool
	// mouseHover controls whether chat items react to pointer motion. It
	// requires mouse reporting to be on as well.
	mouseHover bool
	// lastHover is when a chat hover update was last applied. Motion events
	// inside hoverThrottle are dropped so a fast pointer does not flood the
	// update loop or a remote SSH/tmux link.
	lastHover time.Time
	// backToBottomArea is the screen rectangle of the floating jump-to-end
	// affordance, zero while it is hidden. backToBottomHovered tracks the
	// pointer over it so the pill can brighten without a chat hover.
	backToBottomArea    image.Rectangle
	backToBottomHovered bool
	// pillsRowArea is the screen rect of the painted pill row (not the
	// expanded list), zero when no pills are visible. pillRects records each
	// painted pill's rect and section, pillsHintArea the ctrl+t hint, and
	// pillsHovered/pillsHoverPill track the pointer over them (the pill is
	// 1-based, zero for none).
	pillsRowArea   image.Rectangle
	pillRects      []pillHit
	pillsHintArea  image.Rectangle
	pillsHovered   bool
	pillsHoverPill int
	// headerHintHovered tracks the pointer over the compact ctrl+d hint.
	headerHintHovered bool
	// completionsArea is the @ popup's screen rectangle, refreshed on every
	// Draw so hover, wheel and click can be mapped back to a row.
	completionsArea image.Rectangle
	// mouseRouter holds the pointer targets of the last painted frame, in
	// paint order. Only the surfaces migrated onto it are registered; the
	// rest keep using the legacy mouse handlers.
	mouseRouter *mouse.Router

	focus uiFocusState
	state uiState
	mode  uiInputMode
	// initializeYesSelected is the default choice of the project
	// initialization prompt.
	initializeYesSelected bool

	// Frame memoization (see framecache.go). scrollOnlyUpdate is set by
	// handlers that change nothing but the chat scroll position; frameDirty
	// overrides it when a layout change happens in the same update.
	frames           *frameCache
	scrollOnlyUpdate bool
	frameDirty       bool
	frameSkipPut     bool
	frameGCArmed     bool
	// planReadySessionID holds the session whose plan run emitted the
	// plan-ready marker but has not been confirmed for execution yet. It
	// lets the user reopen the handoff prompt after dismissing it.
	planReadySessionID string
	// modeSwitching is true while the async agent-model update kicked off
	// by setInputMode is still in flight; sending is blocked meanwhile.
	modeSwitching bool
	// modeAdopted is set when mode follows a switch of the shared main
	// agent that another client made (see followMainAgent), and cleared
	// when this client switches.
	modeAdopted bool

	// nativePlan tracks the sideband DSH plan state for the current session.
	// When the plan feature is available, uiInputModePlan is driven by it
	// instead of the local plan agent/sentinel handoff.
	nativePlanSessionID string
	nativePlanState     workspace.PlanModeState
	nativePlanKnown     bool

	// Native recap state. recapCache and recapDismissed are per-session so
	// reopening an unchanged session never re-requests a recap. autoRecap is
	// rendered as a non-transcript chrome row and never enters session
	// history or export.
	recapCache       map[string]recapCacheEntry
	recapDismissed   map[string]string
	autoRecap        autoRecapState
	recapAutoGen     uint64
	recapDialogGen   uint64
	autoRecapHovered bool
	recapRowArea     image.Rectangle
	recapDismissArea image.Rectangle

	// Native side-question (BTW) state. btwThreads retains completed side
	// threads per session in UI memory (never in session history); the
	// in-flight request id lets late results be discarded after cancel,
	// close or session switch.
	btwThreads    map[string][]workspace.SideQuestionTurn
	btwInflight   *btwInflight
	btwRequestSeq uint64
	// btwPanel is the one live BTW state object, shared by the right dock and
	// the narrow overlay fallback. btwDock reports which surface renders it;
	// btwFullscreen expands the dock into the reading scene. btwReturnFocus
	// is the focus owner to restore when the dock closes, and btwDockCursor
	// is the input cursor painted by the last frame.
	btwPanel       *dialog.SideQuestion
	btwDock        bool
	btwFullscreen  bool
	btwReturnFocus uiFocusState
	btwDockCursor  *tea.Cursor

	keyMap KeyMap
	keyenh tea.KeyboardEnhancementsMsg

	dialog *dialog.Overlay
	status *Status

	// isCanceling tracks whether the user has pressed escape once to cancel.
	isCanceling bool

	// bangMode tracks whether the editor is in bang (!) shell mode.
	bangMode     bool
	bangWasEmpty bool // true when bang prompt became empty on last keystroke

	// bangRisk is the advisory risk assessment of the current bang-mode
	// command, recomputed at the end of every Update. Safe outside bang
	// mode.
	bangRisk bang.Assessment

	// pendingBangCommand holds a shell command that was issued before
	// the session finished loading. The loadSessionMsg handler creates
	// the pending UI item and starts execution once the chat list is
	// stable, eliminating races between session load and shell output.
	pendingBangCommand string

	// pendingRewindPrompt is the selected user prompt to restore into the
	// composer after a Rewind here branch session finishes loading.
	// pendingRewindSessionID scopes it to that branch so a later unrelated
	// session load never receives the prompt.
	pendingRewindPrompt    string
	pendingRewindSessionID string

	// bangCancel cancels a running bang-mode shell command. Nil when no
	// bang command is in progress. Set by runShellCommand, cleared by
	// shellResultMsg. Checked by isAgentBusy and cancelAgent so that
	// Escape works for bang commands the same way it does for agent runs.
	bangCancel context.CancelFunc

	// liveBangRuns counts the bang commands this UI ran, and so shows live,
	// whose stored copy has not arrived yet. That copy is skipped so the
	// command shows once; any other stored one, such as a command another
	// client ran in the session, is shown.
	liveBangRuns map[bangRun]int

	header *header

	// sendProgressBar instructs the TUI to send progress bar updates to the
	// terminal.
	sendProgressBar    bool
	progressBarEnabled bool

	// turnOutcome is the result of the last agent turn (done or error),
	// reported to the terminal until the user has seen it. See
	// trackTurnOutcome.
	turnOutcome tea.ProgramState

	// caps hold different terminal capabilities that we query for.
	caps common.Capabilities

	// imageSupport is the live image capability set shared with chat
	// items. Items hold a pointer to it so a late Kitty graphics report
	// still upgrades images already in the transcript.
	imageSupport chat.ImageSupport

	// imageTickPending guards the one follow-up frame scheduled after a
	// frame that laid out new image thumbnails.
	imageTickPending bool

	// Editor components
	textarea textarea.Model

	// composerMouse tracks the multi-click run and drag arming of the
	// composer textarea. It is independent of the chat's click state.
	composerMouse composerPointerState

	// Active inline editor replaces the textarea when non-nil.
	activeInline dialog.InlineEditor
	// inlineCursor stores the cursor from the last inline editor
	// Draw call, used by the cursor positioning logic below.
	inlineCursor *tea.Cursor

	// Attachment list
	attachments *attachments.Attachments
	// composerTokens binds staged attachment StagingIDs to their inline
	// tokens in the composer draft.
	composerTokens map[uint64]string

	readyPlaceholder   string
	workingPlaceholder string

	// Completions state
	completions              *completions.Completions
	completionsOpen          bool
	completionsStartIndex    int
	completionsQuery         string
	completionsPositionStart image.Point // x,y where user typed '@'

	// Chat components
	chat *Chat

	// sidebarLogo keeps a cached version of the sidebar sidebarLogo.
	sidebarLogo string

	// Sidebar scroll state for virtual scrolling.
	sidebarOffset           int  // current scroll offset in lines
	sidebarScrollable       bool // true when sidebar content exceeds available height
	sidebarScrollbarVisible bool
	sidebarScrollbarSeq     int    // sequence number for auto-hide timer
	sidebarMaxOffsetVal     int    // max scroll offset, computed in updateSidebarScrollState
	sidebarContent          string // cached rendered sidebar content
	sidebarTotalLines       int    // total lines in sidebarContent
	sidebarContentHeight    int    // available height for sidebar content
	sidebarContentWidth     int    // available width for sidebar content
	sidebarDrawLogo         string // logo to render (may differ from sidebarLogo for short heights)

	// Sidebar scrollbar pointer geometry, captured by drawSidebar so
	// registration and drag mapping use the exact painted rect.
	sidebarScrollbarArea     image.Rectangle
	sidebarScrollbarGeo      common.ScrollbarGeometry
	sidebarScrollbarHovered  bool
	sidebarScrollbarDragging bool
	sidebarScrollbarGrab     int
	// sidebarScrollbarHideArmed is the hide timeout already scheduled, or
	// zero when none is outstanding.
	sidebarScrollbarHideArmed int

	// Sidebar file hover/click geometry. sidebarHoverFile is 1-based so the
	// zero value means "none" even in minimally built test models.
	sidebarHoverFile   int
	sidebarFileRows    []int // content line index of each modified file
	sidebarContentRect image.Rectangle

	// Sidebar subagent row hover/click geometry. sidebarHoverSubagent is
	// 1-based into sessionSubagents; zero means "none". Rows hold content
	// line spans for hit testing; areas hold the clipped screen rectangles
	// captured during Draw for mouse-region registration.
	sidebarHoverSubagent int
	sidebarSubagentRows  []sidebarSubagentRow
	sidebarSubagentAreas []sidebarSubagentArea

	// Sidebar background-job row hover/click geometry. sidebarHoverJob is
	// 1-based into sessionJobs; zero means "none".
	sidebarHoverJob int
	sidebarJobRows  []sidebarJobRow
	sidebarJobAreas []sidebarJobArea

	// Sidebar goal row hover/click geometry. The goal row is a single
	// optional row above agents/jobs/files.
	sidebarHoverGoal bool
	sidebarGoalRows  []sidebarGoalRow
	sidebarGoalAreas []sidebarGoalArea

	// Notification state
	notifyBackend       notification.Backend
	notifyWindowFocused bool
	// One-time warning flags for non-fatal local failures.
	notificationStyleWarned bool
	gitBranchWarned         bool
	// pendingPermissions holds the tool-call IDs of permission requests
	// awaiting a decision, keyed like the permission dialog. The terminal
	// title marks attention while the set is non-empty.
	pendingPermissions map[string]struct{}
	// permissionQueue holds requests that arrived while another permission
	// modal was already open; they are shown in order as the active one
	// resolves.
	permissionQueue []permission.PermissionRequest
	// approvalMetadata caches sideband advisory approval metadata keyed by
	// callId and approvalId so a pending dialog or a request that arrives
	// after the metadata is enriched exactly once.
	approvalMetadata map[string]permission.ApprovalMetadata
	// permissionPresetRestore remembers the last non-danger sideband preset
	// per session so toggling YOLO off restores the policy the user had
	// before danger-full-access.
	permissionPresetRestore map[string]string
	// custom commands
	customCommands []commands.CustomCommand

	// forceCompactMode tracks whether compact mode is forced by user toggle
	forceCompactMode bool

	// isCompact tracks whether we're currently in compact layout mode (either
	// by user toggle or auto-switch based on window size)
	isCompact bool

	// detailsOpen tracks whether the details panel is open (in compact mode)
	detailsOpen bool
	// detailsPanelArea and detailsFileRects capture the painted details
	// overlay so pointer hits map onto the panel and its file rows. Both
	// are empty while the overlay is closed.
	detailsPanelArea image.Rectangle
	detailsFileRects []image.Rectangle
	// detailsHoverFile is 1-based so zero means "no row".
	detailsHoverFile int

	// pills state
	pillsExpanded      bool
	pillsAutoExpanded  bool
	focusedPillSection pillSection
	// Native queue panel state. nativeQueue is the cached workspace queue
	// for the current session; nativeQueueActive gates whether the pill and
	// Esc controls show it instead of the client promptQueue fallback.
	nativeQueue       []workspace.QueueItem
	nativeQueueActive bool
	// queueSuppressedIDs hides queue rows whose prompts were optimistically
	// echoed into the transcript after steering.
	queueSuppressedIDs map[string]bool
	queueSelected      int
	queueHoverRow      int
	// Painted geometry of the expanded native queue list for pointer hits.
	pillsListArea   image.Rectangle
	queueRowRects   []image.Rectangle
	queueActionHits []queueActionHit
	// promptQueue is what the queue pill shows. Its server side is
	// event-driven with a TTL backstop, fetched off-thread by
	// dispatchPromptQueueRefresh (see workspace_cache.go).
	promptQueue          promptQueue
	promptQueueCheckedAt time.Time
	promptQueueInFlight  bool
	// promptQueueGen is bumped by every queue state transition; an
	// in-flight fetch captures it at dispatch and its result is discarded
	// if the generation has moved on (see workspace_cache.go).
	promptQueueGen uint64
	// agentBusyCache / permModeCache memoize the workspace busy and
	// permission-mode probes (synchronous HTTP round-trips in client/server
	// mode). Reads never probe; refreshes happen off-thread (see
	// workspace_cache.go).
	agentBusyCache    ttlCache
	permModeCache     modeTTLCache
	busyFetchInFlight bool
	// agentReady / agentModel memoize the coordinator readiness and
	// selected model (AgentIsReady/AgentModel are synchronous HTTP GETs in
	// client/server mode, and modelInfo renders them every frame). Seeded
	// once at construction and refreshed by the same off-thread probe as
	// agentBusyCache.
	agentReady bool
	agentModel workspace.AgentModel
	// busyFetchGen is bumped by every busy/permission state transition;
	// like promptQueueGen it lets a stale in-flight probe result be
	// discarded and re-fetched instead of clobbering newer state.
	busyFetchGen uint64
	// probedSessionBusy is the last busy probe of probedSession, covering
	// runs this client did not start.
	probedSession     string
	probedSessionBusy bool
	pillsView         string

	// Todo spinner
	todoSpinner    spinner.Model
	todoIsSpinning bool

	// pending is the turn this client sent; the placeholder items in the
	// chat are derived from it by syncPendingItem.
	pending pendingTurn

	// Session lifecycle state. Creation and loading run off the Update
	// goroutine; these fields drive the loading/error UI and retry.
	creatingSession      bool
	sessionCreateErr     error
	pendingSessionAction *pendingSessionAction
	loadingSession       bool
	loadingSessionID     string
	sessionLoadErr       error
	sessionLoadErrID     string
	// pendingSessionNotices holds transcript notices that arrived before
	// their session was on screen, keyed by session ID ("" means the next
	// session to load).
	pendingSessionNotices map[string][]string
	loadGen               uint64

	// Auth flow state. authCancel cancels the UI wait for an in-flight
	// authenticate; authGen discards late results after a cancel/retry.
	authCancel   context.CancelFunc
	authInFlight bool
	authMethodID string
	authGen      uint64
	// lastSent remembers the last prompt submitted per session so a
	// mid-session auth-required failure can retry it after authentication.
	lastSent map[string]*pendingSessionAction
	// turnRetry holds the last prompt to resend after a turn failed without
	// an assistant error banner (e.g. a pre-turn session load failure).
	turnRetry *pendingSessionAction
	// stalledSessionID/Elapsed hold the current TurnStalled advisory while
	// the turn is still busy; stalledStopArea is the painted Stop button.
	stalledSessionID   string
	stalledElapsed     time.Duration
	stalledIdleTimeout time.Duration
	stalledStopArea    image.Rectangle

	// preThemeStyles stores the styles before a theme preview so we can revert.
	preThemeStyles *styles.Styles

	// program is the running Bubble Tea program, set via SetProgram. It is
	// needed to release and restore the terminal when a terminal-based GPG
	// pinentry dialog takes over the screen.
	program *tea.Program

	// resumeCommand brings Crush back after the terminal restarts, and
	// quitting is set once the user quits so the terminal forgets it. See
	// programResume.
	resumeCommand []string
	quitting      bool

	// pinentryActive tracks whether the terminal is currently handed over
	// to a pinentry dialog; pinentryTouchPending tracks whether the status
	// bar shows the security key touch hint.
	pinentryActive       bool
	pinentryTouchPending bool
	// pinentryCtrlL tracks whether the active pinentry dialog is an
	// ncurses flavor that repaints its UI on Ctrl-L.
	pinentryCtrlL bool
	// pinentryTermMu serializes terminal release/restore commands, which
	// Bubble Tea runs on separate goroutines.
	pinentryTermMu sync.Mutex

	// mouse highlighting related state
	lastClickTime time.Time
	hoverX        int
	hoverY        int
	// animClock drives every spinner, in the transcript and the chrome,
	// and all live elapsed timers shown in the chrome.
	animClock animClock
	// chromeTimerSig is the rendered chrome timer text of the last drawn
	// frame or accepted tick. Ticks only invalidate the frame cache when
	// this signature changes, so sub-second spinner ticks do not repaint
	// 1-second timers unnecessarily.
	chromeTimerSig string
	// frameNow freezes the timer clock for one Draw pass so every timer
	// painted in the frame and the baseline signature agree on the time.
	frameNow    time.Time
	frameNowSet bool

	// gitBranch is the workspace's checked-out branch as of the last poll,
	// empty when there is none to show. Reading it costs a file read
	// locally and a request in client/server mode, so renders take it from
	// here rather than asking the workspace per frame.
	gitBranch string

	// nerdFonts reports whether the terminal renders Nerd Font glyphs.
	nerdFonts bool

	// Prompt history for up/down navigation through previous messages.
	promptHistory struct {
		messages []string
		index    int
		draft    string
	}
	// promptStore persists prompt history outside the transcript, so recall
	// survives sessions and needs no database.
	promptStore *prompthistory.Store
}

// New creates a new instance of the [UI] model.
func New(com *common.Common, initialSessionID string, continueLast bool) *UI {
	// Editor components
	ta := textarea.New()
	ta.SetStyles(com.Styles.Editor.Textarea)
	ta.ShowLineNumbers = false
	ta.CharLimit = -1
	ta.SetVirtualCursor(false)
	ta.DynamicHeight = true
	ta.MinHeight = TextareaMinHeight
	ta.MaxHeight = TextareaMaxHeight
	// Keep "ctrl+a" for line-start (the textarea default); bind select-all
	// to "ctrl+shift+a" instead (line-start is also available via "home").
	ta.KeyMap.LineStart = key.NewBinding(
		key.WithKeys("home", "ctrl+a"),
		key.WithHelp("home", "line start"),
	)
	ta.KeyMap.SelectAll = key.NewBinding(
		key.WithKeys("ctrl+shift+a"),
		key.WithHelp("ctrl+shift+a", "select all"),
	)
	// Copying is handled by crush's keymap (Editor.CopySelection) so it can
	// use crush's clipboard backend and user feedback; disable the
	// textarea's built-in copy binding.
	ta.KeyMap.CopySelection = key.NewBinding()
	ta.Focus()

	ch := NewChat(com, com.Config().Options.TUI.Scrollbar)

	keyMap := DefaultKeyMap()

	// Completions component
	comp := completions.New(
		com.Styles.Completions.Normal,
		com.Styles.Completions.Focused,
		com.Styles.Completions.Hovered,
		com.Styles.Completions.Match,
	)
	comp.SetScrollbarStyles(com.Styles)

	todoSpinner := spinner.New(
		spinner.WithSpinner(spinner.MiniDot),
		spinner.WithStyle(com.Styles.Pills.TodoSpinner),
	)

	// Attachments component
	attachments := attachments.New(attachments.NewRenderer(com.Styles.Attachments))

	header := newHeader(com)

	ui := &UI{
		com:                 com,
		dialog:              dialog.NewOverlay(),
		keyMap:              keyMap,
		textarea:            ta,
		chat:                ch,
		header:              header,
		completions:         comp,
		attachments:         attachments,
		todoSpinner:         todoSpinner,
		mouseRouter:         mouse.NewRouter(),
		frames:              newFrameCache(frameCacheTTL, frameCacheMaxEntries),
		notifyBackend:       notification.NoopBackend{},
		notifyWindowFocused: true,
		initialSessionID:    initialSessionID,
		continueLastSession: continueLast,
		promptStore:         newPromptStore(com.Config()),
	}

	status := NewStatus(com, ui)

	// Seed the permission-mode cache once at construction; afterwards it is
	// kept fresh by write-through toggles and off-thread refreshes so Update
	// and View never probe the workspace synchronously.
	permMode := com.Workspace.PermissionMode()
	ui.permModeCache.set(permMode)

	// Seed the memoized agent ready/model state the same way so the first
	// frame renders the model info; the busy probe keeps it fresh
	// afterwards.
	if com.Workspace.AgentIsReady() {
		ui.agentReady = true
		ui.agentModel = com.Workspace.AgentModel()
	}
	ui.mode = uiInputModeCode
	ui.status = status
	if !ui.syncSidebandPermissionPresentation() {
		ui.setEditorPrompt(permMode)
	}
	ui.randomizePlaceholders()
	ui.textarea.Placeholder = ui.readyPlaceholder

	// Initialize compact mode from config
	ui.forceCompactMode = com.Config().Options.TUI.CompactMode

	desiredState := uiLanding
	desiredFocus := uiFocusEditor
	if n, _ := com.Workspace.ProjectNeedsInitialization(); n {
		desiredState = uiInitialize
	}

	// set initial state
	ui.setState(desiredState, desiredFocus)

	opts := com.Config().Options

	// disable indeterminate progress bar
	ui.progressBarEnabled = opts.Progress == nil || *opts.Progress
	// enable transparent mode
	ui.isTransparent = opts.TUI.IsTransparent()
	// enable mouse support (default on)
	ui.mouseEnabled = opts.TUI.Mouse == nil || *opts.TUI.Mouse
	// enable pointer hover tracking (default on)
	ui.mouseHover = opts.TUI.IsMouseHoverEnabled()

	return ui
}

// SetProgram gives the model a handle to the running Bubble Tea program.
// It is used to release and restore the terminal when a terminal-based GPG
// pinentry dialog takes over the screen. Must be called before the program
// starts processing pinentry events.
func (m *UI) SetProgram(program *tea.Program) {
	m.program = program
}

// Init initializes the UI model.
func (m *UI) Init() tea.Cmd {
	var cmds []tea.Cmd
	// load the user commands async
	cmds = append(cmds, m.loadCustomCommands())
	// load initial session if specified
	initialSession := m.loadInitialSession()
	if initialSession != nil {
		cmds = append(cmds, initialSession)
	}
	// Prompt recall is a local file read now, so it is loaded once at boot
	// rather than reloaded per session.
	cmds = append(cmds, m.loadPromptHistory())
	// Prime the memoized model state off-thread.
	cmds = append(cmds, m.updateAgentModelCmd(func() tea.Msg {
		_ = m.com.Workspace.UpdateAgentModel(context.TODO())
		return nil
	}))
	// Prime the memoized busy/permission state off-thread.
	if cmd := m.dispatchBusyRefresh(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	// The branch is shown from the first frame on, so read it now and keep
	// polling for checkouts made outside Crush.
	cmds = append(cmds, m.fetchGitBranch(), m.gitBranchTicker())
	cmds = append(cmds, detectNerdFonts(m.com.Config().Options.TUI))
	return tea.Batch(cmds...)
}

// loadInitialSession loads the initial session if one was specified on startup.
func (m *UI) loadInitialSession() tea.Cmd {
	switch {
	case m.state != uiLanding:
		// Only load if we're in landing state (i.e., fully configured)
		return nil
	case m.initialSessionID != "":
		return m.beginSessionLoad(m.initialSessionID)
	case m.continueLastSession:
		return m.beginContinueLastSession()
	default:
		return nil
	}
}

// sendNotification returns a command that sends a notification if allowed by policy.
func (m *UI) sendNotification(n notification.Notification) tea.Cmd {
	if !m.shouldSendNotification() {
		return nil
	}

	return m.notifyBackend.Send(n)
}

// selectNotificationBackend chooses the appropriate notification backend based
// on terminal capabilities, environment, and user configuration. This is a pure
// function that should be called once during initialization or when capabilities
// change.
func selectNotificationBackend(caps common.Capabilities, cfg *config.Config) notification.Backend {
	// Check for explicit user preference first.
	if cfg != nil && cfg.Options != nil && cfg.Options.Notifications != "" {
		switch cfg.Options.Notifications {
		case "native":
			if !notification.NativeSupported {
				slog.Debug("Native notifications unavailable on this platform; using OSC backend", "osc99_supported", caps.OSC99Notifications)
				return notification.NewOSCBackend(notification.Icon, caps.OSC99Notifications)
			}
			slog.Debug("Using native backend (user preference)")
			return notification.NewNativeBackend(notification.Icon)
		case "osc":
			slog.Debug("Using OSC backend (user preference)", "osc99_supported", caps.OSC99Notifications)
			return notification.NewOSCBackend(notification.Icon, caps.OSC99Notifications)
		case "bell":
			slog.Debug("Using bell backend (user preference)")
			return notification.NewBellBackend()
		case "disabled":
			slog.Debug("Notifications disabled (user preference)")
			return notification.NoopBackend{}
		case "auto":
			// Fall through to auto-detection below.
		default:
			slog.Warn("Unknown notification style, using auto", "style", cfg.Options.Notifications)
		}
	}

	// Auto-detect based on environment and capabilities.
	_, isSSH := caps.Env.LookupEnv("SSH_TTY")

	// SSH sessions use terminal-based notifications (OSC 99 or 777).
	if isSSH {
		slog.Debug("Selected OSCBackend for SSH session", "osc99_supported", caps.OSC99Notifications)
		return notification.NewOSCBackend(notification.Icon, caps.OSC99Notifications)
	}

	// Local sessions: prefer OSC on macOS because the native backend (beeep)
	// uses terminal-notifier or AppleScript, which is slow and doesn't display
	// icons properly. Also prefer OSC where native notifications are unavailable
	// (illumos/solaris). OSC 99 provides a polished experience with icon support.
	if runtime.GOOS == "darwin" || !notification.NativeSupported {
		slog.Debug("Selected OSCBackend for local session", "osc99_supported", caps.OSC99Notifications, "native_supported", notification.NativeSupported)
		return notification.NewOSCBackend(notification.Icon, caps.OSC99Notifications)
	}

	// Non-macOS local sessions use native OS notifications if focus events are supported.
	// Without focus events, we can't suppress notifications when focused, so
	// we disable them entirely to avoid spamming the user.
	if caps.ReportFocusEvents {
		slog.Debug("Selected NativeBackend for local session")
		return notification.NewNativeBackend(notification.Icon)
	}

	slog.Debug("Selected NoopBackend (focus events not supported)")
	return notification.NoopBackend{}
}

func (m *UI) updateNotificationBackend() tea.Cmd {
	cfg := m.com.Config()
	if cfg != nil && cfg.Options != nil {
		switch cfg.Options.Notifications {
		case "", "auto", "native", "osc", "bell", "disabled":
		default:
			if !m.notificationStyleWarned {
				m.notificationStyleWarned = true
				cmd := util.ReportWarn(fmt.Sprintf("Unknown notification style %q; using auto.", cfg.Options.Notifications))
				m.notifyBackend = selectNotificationBackend(m.caps, cfg)
				return cmd
			}
		}
	}
	m.notifyBackend = selectNotificationBackend(m.caps, cfg)
	return nil
}

// shouldSendNotification returns true if notifications should be sent based on
// current state. Focus reporting must be supported, window must not be
// focused, and notifications must not be disabled in config.
func (m *UI) shouldSendNotification() bool {
	cfg := m.com.Config()
	if cfg != nil && cfg.Options != nil && cfg.Options.Notifications == "disabled" {
		return false
	}
	return m.caps.ReportFocusEvents && !m.notifyWindowFocused
}

// setState changes the UI state and focus.
func (m *UI) setState(state uiState, focus uiFocusState) {
	if state == uiLanding {
		// Always turn off compact mode when going to landing
		m.isCompact = false
	}
	m.state = state
	m.focus = focus
	// Changing the state may change layout, so update it.
	m.updateLayoutAndSize()
}

// loadCustomCommands loads the custom commands asynchronously.
func (m *UI) loadCustomCommands() tea.Cmd {
	return func() tea.Msg {
		customCommands, err := commands.LoadCustomCommands(m.com.Config())
		if err != nil {
			slog.Error("Failed to load custom commands", "error", err)
			return userCommandsLoadedMsg{Commands: customCommands, err: err}
		}
		return userCommandsLoadedMsg{Commands: customCommands}
	}
}

// applyChatScroll scrolls the chat by lines and, if the selection is then
// outside the viewport, moves it to the nearest visible edge. The selection
// is moved rather than scrolled to so a large coalesced delta is applied in
// full instead of being rewound to the selected item.
func (m *UI) applyChatScroll(lines int) {
	m.chat.ScrollBy(lines)
	if m.chat.SelectedItemInView() {
		return
	}
	if lines > 0 && m.chat.AtBottom() {
		m.chat.SelectLast()
		return
	}
	m.chat.SelectNearestInView(lines < 0)
}

// Update handles updates to the UI model.
func (m *UI) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Update has many early returns; a deferred refresh keeps the bang
	// risk strip in step with the editor after every one of them.
	defer m.refreshBangRisk()
	// Early returns bypass the tail below, which re-arms the shared clock.
	// They can still close a dialog, hide a session, or clear the live
	// timers, so stop a now-idle clock here without injecting a command
	// into callers' specific command streams.
	finalized := false
	defer func() {
		if finalized {
			return
		}
		if !m.animatingNeeded() {
			m.animClock.stop()
		}
	}()
	var cmds []tea.Cmd
	m.beginFrameUpdate()
	m.syncClock()
	// Update terminal capabilities
	m.caps.Update(msg)
	if m.chat != nil && m.syncImageSupport() {
		// A capability flip changes how images render (markers vs
		// graphics): drop the cached frames so the transcript redraws.
		m.chat.Restyle()
		m.invalidateFrames()
	}
	m.trackTurnOutcome(msg)
	switch msg := msg.(type) {
	case tea.EnvMsg:
		// Is this Windows Terminal?
		if !m.sendProgressBar {
			m.sendProgressBar = slices.Contains(msg, "WT_SESSION")
		}
		cmds = append(cmds, common.QueryCmd(uv.Environ(msg)))
	case tea.ModeReportMsg:
		if cmd := m.updateNotificationBackend(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case uv.UnknownOscEvent:
		if cmd := m.updateNotificationBackend(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case tea.FocusMsg:
		m.notifyWindowFocused = true
	case tea.BlurMsg:
		m.notifyWindowFocused = false
		m.clearChatHover()
	case chat.ImageTransmittedMsg:
		if item := m.chat.MessageItem(msg.ItemID); item != nil {
			if assistant, ok := item.(*chat.AssistantMessageItem); ok {
				assistant.ImageTransmitted()
			}
		}
	case chat.ImagePreviewMsg:
		cmds = append(cmds, m.openImagePreview(msg))
	case dialog.ImagePreviewReadyMsg:
		// The upload landed; repaint so the card shows the image instead
		// of its fallback.
		m.invalidateFrames()
	case attachments.ImageTransmittedMsg:
		// A composer or echoed-message thumbnail landed. Drop the echoed
		// user-message caches so they redraw with the image.
		m.invalidateFrames()
		m.chat.RefreshUserAttachments()
	case imageRenderTickMsg:
		m.imageTickPending = false
	case dialog.CollapseInlineMsg:
		m.focusActiveInline(uiFocusMain)
	case pubsub.Event[workspace.RunComplete]:
		m.clearTurnStalled(msg.Payload.SessionID)
		m.endPendingTurn(msg.Payload.SessionID)
		m.clearAutoRecapOnActivity(msg.Payload.SessionID)
		cmds = append(cmds, m.handleRunCompleteError(msg.Payload)...)
		if cmd := m.handlePlanHandoff(msg.Payload); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case pubsub.Event[workspace.TurnStalled]:
		m.handleTurnStalled(msg.Payload)
	case busyStateMsg:
		cmds = append(cmds, m.applyBusyState(msg)...)
	case promptQueueMsg:
		cmds = append(cmds, m.applyPromptQueue(msg)...)
	case queueActionResultMsg:
		cmds = append(cmds, m.applyQueueActionResult(msg))
	case steerPromptResultMsg:
		cmds = append(cmds, m.applySteerPromptResult(msg))
	case agentModelChangedMsg:
		// The coordinator model changed (selection, thinking, reasoning):
		// re-fetch the memoized ready/model state off-thread.
		m.invalidateBusyCaches()
		if cmd := m.dispatchBusyRefresh(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case agentRunSubmittedMsg:
		// The fetch below shows the prompt if it was queued.
		m.promptQueue.Settle(msg.pendingID)
		if msg.err != nil {
			// A rejected queued submission must not retire the genuinely
			// running turn's pending spinner/clock. Only a head submission
			// that never started has a pending turn of its own to end.
			if !msg.queued {
				m.endPendingTurn(msg.sessionID)
			}
			cmds = append(cmds, util.ReportError(msg.err))
		}
		// A prompt was just accepted (run started or enqueued): fetch the
		// authoritative busy/queue state to confirm the optimistic values
		// sendMessage wrote.
		m.invalidateBusyCaches()
		m.invalidatePromptQueue()
		if cmd := m.dispatchBusyRefresh(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if cmd := m.dispatchPromptQueueRefresh(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case sessionCreatedMsg:
		cmds = append(cmds, m.handleSessionCreated(msg)...)
	case sessionLoadFailedMsg:
		if msg.gen != 0 && msg.gen != m.loadGen {
			break
		}
		m.loadingSession = false
		m.loadingSessionID = ""
		m.sessionLoadErr = msg.err
		m.sessionLoadErrID = msg.sessionID
		if m.pendingRewindSessionID != "" && m.pendingRewindSessionID == msg.sessionID {
			m.clearPendingRewindPrompt()
		}
		if msg.err != nil {
			cmds = append(cmds, util.ReportError(fmt.Errorf("Could not load session: %w", msg.err)))
		}
	case loadSessionMsg:
		if msg.gen != 0 && msg.gen != m.loadGen {
			break
		}
		m.loadingSession = false
		m.loadingSessionID = ""
		m.sessionLoadErr = nil
		m.sessionLoadErrID = ""
		m.turnRetry = nil
		m.clearTurnStalled("")
		if m.forceCompactMode {
			m.isCompact = true
		}
		// Plan mode is scoped to the session it was enabled in: switching
		// to another session falls back to code mode and drops any pending
		// plan handoff. (Loading the session that was just created for the
		// first plan-mode prompt is not a switch; the IDs match then.)
		if m.session == nil || m.session.ID != msg.session.ID {
			if cmd := m.resetPlanModeState(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			m.turnOutcome = ""
			if m.dialog != nil {
				m.dialog.CloseDialog(dialog.GoalID)
			}
			m.resetRecapForSessionSwitch()
			if cmd := m.resetSideQuestionForSessionSwitch(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		m.setState(uiChat, m.focus)
		m.session = msg.session
		m.syncNativePlanStateForSession(msg.session.ID)
		m.syncSidebandPermissionPresentation()
		// The load already read the agent/model the workspace resolves for
		// this session; take it now so the header and sidebar stop showing
		// the previous session's label (a session without model options
		// reports the agent alone, replacing the stale name).
		m.agentModel = msg.model
		m.sidebarOffset = 0
		m.sessionFiles = msg.files
		m.sessionSubagents = msg.subagents
		m.sessionJobs = msg.jobs
		m.sessionGoal = msg.goal
		if workspace.GoalHostAvailable(m.com.Workspace) {
			m.sessionGoal = m.loadSessionGoal(msg.session.ID)
		}
		if cmd := m.refreshSessionJobs(msg.session.ID); cmd != nil {
			cmds = append(cmds, cmd)
		}
		// Session switch: the memoized busy state and queued prompts
		// belong to the previous session. Drop them and re-fetch
		// off-thread so the queue pill and esc behavior track the new
		// session instead of a stale one.
		m.invalidateBusyCaches()
		m.invalidatePromptQueue()
		m.promptQueue.Reset()
		m.promptQueueCheckedAt = time.Time{}
		m.clearQueueSuppression()
		m.nativeQueue, m.nativeQueueActive = m.loadNativeQueue(msg.session.ID)
		m.queueSelected = 0
		m.queueHoverRow = 0
		if cmd := m.dispatchBusyRefresh(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if cmd := m.dispatchPromptQueueRefresh(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		msgs := msg.messages
		if cmd := m.setSessionMessages(msgs); cmd != nil {
			cmds = append(cmds, cmd)
		}
		// Refresh the auto recap for the loaded transcript; unchanged
		// activity reuses the per-session cache without a server call.
		m.clearAutoRecap(msg.session.ID, false)
		if cmd := m.maybeAutoRecap(msg.session.ID, msgs); cmd != nil {
			cmds = append(cmds, cmd)
		}
		m.flushPendingSessionNotices(msg.session.ID)
		if cmd := m.autoExpandPillsIfReasonable(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		// If a bang command was issued before the session finished
		// loading, start it now that the chat list is stable.
		if m.pendingBangCommand != "" {
			cmds = append(cmds, m.runShellCommand(m.pendingBangCommand))
			m.pendingBangCommand = ""
		}
		if hasInProgressTodo(m.session.Todos) {
			// only start spinner if there is an in-progress todo
			if m.isAgentBusy() {
				m.todoIsSpinning = true
				cmds = append(cmds, m.todoSpinner.Tick)
			}
			m.updateLayoutAndSize()
		}
		// Prompt recall is flat across sessions, so switching only resets
		// the navigation cursor.
		m.historyReset()
		m.updateLayoutAndSize()
		// A rewind restores the selected prompt only after the new branch
		// is actually active. If this load failed instead, the original
		// session stays active and the pending prompt is cleared above.
		if m.pendingRewindSessionID == msg.session.ID {
			prompt := m.pendingRewindPrompt
			m.clearPendingRewindPrompt()
			if cmd := m.restoreRewindPrompt(prompt); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}

	case forkSessionMsg:
		if msg.err != nil {
			cmds = append(cmds, util.ReportError(msg.err))
			break
		}
		if msg.session == nil || msg.session.ID == "" {
			cmds = append(cmds, util.ReportWarn("The agent returned no forked session."))
			break
		}
		// Land in the fork: loading it also reports it as the current
		// session and refreshes the transcript the workspace copied.
		cmds = append(cmds, m.beginSessionLoad(msg.session.ID))

	case sessionCutMsg:
		cmds = append(cmds, m.handleSessionCut(msg)...)

	case sessionFilesUpdatesMsg:
		// A refresh for a session the user already left must not clobber
		// the new session's list.
		if m.session == nil || (msg.sessionID != "" && msg.sessionID != m.session.ID) {
			break
		}
		m.sessionFiles = msg.sessionFiles

	case jobsRefreshedMsg:
		m.applyJobsRefreshed(msg)

	case jobsPickerLoadedMsg:
		cmds = append(cmds, m.handleJobsPickerLoaded(msg))

	case subagentPromptResultMsg:
		cmds = append(cmds, m.handleSubagentPromptResult(msg))

	case modeSwitchedMsg:
		m.modeSwitching = false
		cmds = append(cmds, m.applyModeSwitch(msg)...)

	case nativePlanSwitchedMsg:
		m.modeSwitching = false
		cmds = append(cmds, m.handleNativePlanSwitched(msg)...)

	case sendMessageMsg:
		cmds = append(cmds, m.sendMessage(msg.Content, msg.Attachments...))

	case fileCompletionResultMsg:
		if cmd := m.handleFileCompletionResult(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}

	case infoDialogMsg:
		m.openInfoDialog(msg.title, msg.body)

	case sessionRenamedMsg:
		if m.session != nil && m.session.ID == msg.session.ID {
			m.session = &msg.session
		}
		cmds = append(cmds, util.ReportInfo("Session renamed to "+msg.session.Title))

	case userCommandsLoadedMsg:
		m.customCommands = msg.Commands
		if msg.err != nil {
			cmds = append(cmds, util.ReportWarn("Could not load custom commands: "+util.FormatError(msg.err)))
		}
		dia := m.dialog.Dialog(dialog.CommandsID)
		if dia == nil {
			break
		}

		commands, ok := dia.(*dialog.Commands)
		if ok {
			commands.SetCustomCommands(m.customCommands)
		}

	case mcpConfigItemsMsg:
		if dia := m.dialog.Dialog(dialog.MCPConfigID); dia != nil {
			if editor, ok := dia.(*dialog.MCPConfig); ok {
				editor.SetItems(msg.items)
				editor.SetSupport(m.mcpConfigSupport())
			}
		}

	case promptHistoryLoadedMsg:
		m.promptHistory.messages = msg.messages
		m.promptHistory.index = -1
		m.promptHistory.draft = ""
		if msg.err != nil {
			cmds = append(cmds, util.ReportWarn("Could not load prompt history: "+util.FormatError(msg.err)))
		}

	case closeDialogMsg:
		m.dialog.CloseFrontDialog()

	case pubsub.Event[session.Session]:
		m.applySessionDialogEvent(msg)
		if msg.Type == pubsub.DeletedEvent {
			if m.session != nil && m.session.ID == msg.Payload.ID {
				if cmd := m.newSession(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
			break
		}
		if m.session != nil && msg.Payload.ID == m.session.ID {
			prevHasInProgress := hasInProgressTodo(m.session.Todos)
			prevPillsHeight := m.pillsAreaHeight()
			m.session = &msg.Payload
			if !prevHasInProgress && hasInProgressTodo(m.session.Todos) {
				m.todoIsSpinning = true
				cmds = append(cmds, m.todoSpinner.Tick)
			}
			// The pills panel reserves vertical space that the chat area
			// must yield. Recompute the layout whenever that footprint
			// changes (todos appearing, the list growing, etc.) so the
			// box renders on first paint rather than waiting for a toggle.
			// When the footprint is unchanged we still re-render the pill
			// content so status changes (e.g. the in-progress spinner)
			// show up.
			if m.pillsAreaHeight() != prevPillsHeight {
				m.updateLayoutAndSize()
			} else {
				m.renderPills()
			}
			m.autoExpandPillsIfReasonable()
		}
	case pubsub.Event[message.Message]:
		if m.session == nil {
			break
		}
		if msg.Payload.SessionID != m.session.ID {
			break
		}
		m.clearTurnStalled(msg.Payload.SessionID)
		switch msg.Type {
		case pubsub.CreatedEvent:
			if msg.Payload.Role == message.User {
				m.clearAutoRecapOnActivity(msg.Payload.SessionID)
			}
			cmds = append(cmds, m.appendSessionMessage(msg.Payload))
			// A new message is a run boundary — a user prompt starting
			// a turn or the agent replying/dequeueing. Drop the
			// memoized busy state and re-fetch it and the queue
			// off-thread. Per-chunk UpdatedEvents deliberately do NOT
			// trigger this: during streaming that would put workspace
			// probes on every token.
			m.invalidateBusyCaches()
			m.invalidatePromptQueue()
			if cmd := m.dispatchBusyRefresh(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			if cmd := m.dispatchPromptQueueRefresh(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		case pubsub.UpdatedEvent:
			cmds = append(cmds, m.updateSessionMessage(msg.Payload))
		case pubsub.DeletedEvent:
			m.chat.RemoveMessage(msg.Payload.ID)
		}
		// start the spinner if there is a new message
		if hasInProgressTodo(m.session.Todos) && m.isAgentBusy() && !m.todoIsSpinning {
			m.todoIsSpinning = true
			cmds = append(cmds, m.todoSpinner.Tick)
		}
		// stop the spinner if the agent is not busy anymore
		if m.todoIsSpinning && !m.isAgentBusy() {
			m.todoIsSpinning = false
		}
		// there is a number of things that could change the pills here so we want to re-render
		m.renderPills()
	case workspace.SessionCacheWarning:
		if cmd := m.handleSessionCacheWarning(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case workspace.ConfigOptionNotice:
		if cmd := m.handleConfigOptionNotice(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case workspace.AgentExited:
		cmds = append(cmds, m.handleAgentExited(msg)...)
	case workspace.SessionWarning:
		cmds = append(cmds, m.handleSessionWarning(msg)...)
	case workspace.PermissionModeWarning:
		cmds = append(cmds, m.handlePermissionModeWarning(msg)...)
	case workspace.PermissionPresetsUpdate:
		cmds = append(cmds, m.handlePermissionPresetsUpdate(msg)...)
	case workspace.ApprovalMetadata:
		cmds = append(cmds, m.handleApprovalMetadata(msg)...)
	case permissionPresetSetMsg:
		cmds = append(cmds, m.handlePermissionPresetSet(msg)...)
	case workspace.FileChangesUpdate:
		cmds = append(cmds, m.handleFileChanges(msg))
	case workspace.SubagentsUpdate:
		m.handleSubagentsUpdate(msg)
	case workspace.JobsUpdate:
		m.handleJobsUpdate(msg)
	case workspace.GoalsUpdate:
		m.handleGoalsUpdate(msg)
	case goalControlMsg:
		cmds = append(cmds, m.handleGoalControl(msg))
	case workspace.CommandsUpdate:
		m.refreshAgentCommands(msg.SessionID)
	case workspace.PlanModeUpdate:
		cmds = append(cmds, m.handlePlanModeUpdate(msg)...)
	case recapGenerateMsg:
		if cmd := m.handleRecapGenerateMsg(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case sideQuestionResultMsg:
		if cmd := m.handleSideQuestionResult(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case sideQuestionCancelMsg:
		// Best-effort cancel acknowledgement; errors stay out of the
		// transcript.
		if msg.err != nil {
			slog.Debug("Side question cancel failed", "session_id", msg.sessionID, "request_id", msg.requestID, "error", msg.err)
		}
	case workspace.CompactionUpdate:
		m.syncCompactions(msg.SessionID)
	case workspace.QueueUpdate:
		cmds = append(cmds, m.handleQueueUpdate(msg)...)
	case pubsub.Event[permission.PermissionRequest]:
		payload := msg.Payload
		if meta, ok := m.approvalMetadataForRequest(payload); ok {
			permission.ApplyApprovalMetadata(&payload, meta)
			m.applyApprovalMetadataToPending(meta)
		}
		m.trackPermissionRequest(payload)
		// The server re-sends a pending request whenever a client reports
		// its session; keep the dialog or queue entry already holding it, so
		// its scroll, diff mode, and selected button survive, and don't
		// notify again.
		if m.hasPermissionRequest(payload) {
			break
		}
		if cmd := m.openPermissionsDialog(payload); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if cmd := m.sendNotification(notification.Notification{
			Title:   "Crush is waiting...",
			Message: fmt.Sprintf("Permission required to execute \"%s\"", payload.ToolName),
		}); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case pubsub.Event[permission.PermissionNotification]:
		if cmd := m.handlePermissionNotification(msg.Payload); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case pubsub.Event[question.Request]:
		// CRUSH_QUESTIONS_PIPED=1: another client (an editor Crush runs in)
		// shows the questions and answers them, so this UI doesn't ask twice.
		// Skip the scroll and notification too: the server re-sends a pending
		// batch whenever a client reports its session, so both would repeat.
		if piped, _ := strconv.ParseBool(os.Getenv("CRUSH_QUESTIONS_PIPED")); piped {
			break
		}
		if !m.openBatchFormDialog(msg.Payload) {
			break // a replay of the batch the form already shows
		}
		m.chat.ScrollToBottom()
		if cmd := m.sendNotification(notification.Notification{
			Title:   "Crush is waiting...",
			Message: fmt.Sprintf("%d questions need your input", len(msg.Payload.Questions)),
		}); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case pubsub.Event[question.Notification]:
		m.handleQuestionNotification(msg.Payload)
	case cancelTimerExpiredMsg:
		m.isCanceling = false
	case tea.TerminalVersionMsg:
		termVersion := strings.ToLower(msg.Name)
		// Only enable progress bar for the following terminals.
		if !m.sendProgressBar {
			m.sendProgressBar = xstrings.ContainsAnyOf(termVersion, "ghostty", "iterm2", "rio")
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		// The pointer coordinates and layout are stale after a resize.
		m.clearChatHover()
		// Suppress the chat's full-height scan during the resize so a drag
		// only reflows visible items; it settles (and recomputes) shortly
		// after the last resize event.
		if m.state == uiChat {
			cmds = append(cmds, m.chat.BeginResize())
		}
		m.updateLayoutAndSize()
		if cmd := m.syncSideQuestionPresentation(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if m.state == uiChat && m.chat.Follow() {
			m.chat.ScrollToBottom()
		}
		// Let an open overlay re-fit to the new screen; the image preview
		// uploads a new size and returns the command through ActionCmd.
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	case tea.KeyboardEnhancementsMsg:
		m.keyenh = msg
		if msg.SupportsKeyDisambiguation() {
			m.keyMap.Models.SetHelp("ctrl+m", "models")
			m.keyMap.Editor.Newline.SetHelp("shift+enter", "newline")
		}
	case copyChatHighlightMsg:
		cmds = append(cmds, m.copyChatHighlight())
	case DelayedClickMsg:
		// Handle delayed single-click action (e.g., expansion).
		m.chat.HandleDelayedClick(msg)
	case tea.MouseClickMsg:
		// Migrated surfaces (modal, popup, pill, sidebar rows) get first
		// refusal from the z-ordered router; an opaque modal claims clicks
		// anywhere so nothing underneath reacts to them.
		if handled, cmd := m.router().Press(tea.Mouse(msg)); handled {
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			return m, tea.Batch(cmds...)
		}

		// Pass mouse events to dialogs first if any are open.
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return m, tea.Batch(cmds...)
		}

		// A right click on a transcript block opens its action menu at the
		// pointer. It deliberately does not select or focus the block.
		if msg.Button == tea.MouseRight && m.openMessageActionsAtPointer(msg.X, msg.Y) {
			return m, tea.Batch(cmds...)
		}

		// The @ popup selects the clicked row without inserting it.
		if m.completionsOpen && msg.Button == tea.MouseLeft && image.Pt(msg.X, msg.Y).In(m.completionsArea) {
			localX := msg.X - m.completionsArea.Min.X
			localY := msg.Y - m.completionsArea.Min.Y
			if m.completions.HandleScrollbarPress(localX, localY) {
				m.invalidateFrames()
				return m, tea.Batch(cmds...)
			}
			if m.completions.SelectAt(localX, localY) {
				m.invalidateFrames()
			}
			return m, tea.Batch(cmds...)
		}

		// A click starts a selection/focus interaction; it is not hover.
		// Drop the keyboard message cursor first: a click on a message
		// re-establishes it on that item, a click elsewhere leaves none.
		m.clearChatHover()
		m.chat.ClearMessageFocus()

		// A click on the jump-to-end pill returns to the newest message.
		if msg.Button == tea.MouseLeft && m.backToBottomHit(msg.X, msg.Y) {
			m.chat.ScrollToBottom()
			m.chat.SelectLast()
			m.backToBottomHovered = false
			m.invalidateFrames()
			return m, tea.Batch(cmds...)
		}

		// Clicking a modified-file row opens it in the external editor.
		if m.state == uiChat && !m.isCompact {
			if index := m.sidebarFileAt(msg.X, msg.Y); index >= 0 {
				if cmd := m.openSessionFile(index); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return m, tea.Batch(cmds...)
			}
			if index := m.sidebarSubagentAt(msg.X, msg.Y); index >= 0 {
				if cmd := m.clickSidebarSubagent(index); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return m, tea.Batch(cmds...)
			}
			if index := m.sidebarJobAt(msg.X, msg.Y); index >= 0 {
				if cmd := m.clickSidebarJob(index); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return m, tea.Batch(cmds...)
			}
			if m.sidebarGoalAt(msg.X, msg.Y) {
				if cmd := m.clickSidebarGoal(); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return m, tea.Batch(cmds...)
			}
		}

		// Route clicks to inline editors that support mouse interaction.
		// Only the left button activates a button or starts a selection;
		// right and middle belong to the transcript context menu.
		if m.activeInline != nil && isLeftClick(msg.Button) {
			if selectable, ok := m.activeInline.(dialog.MouseSelectableEditor); ok &&
				selectable.HandleMouseDown(msg.X, msg.Y) {
				return m, tea.Batch(cmds...)
			}
			if clickable, ok := m.activeInline.(dialog.MouseClickableEditor); ok {
				if done, handled := clickable.HandleMouseClick(msg.X, msg.Y); handled {
					if done {
						prev := m.activeInline
						m.activeInline = nil
						m.textarea.Focus()
						m.updateLayoutAndSize()
						if cod, ok := prev.(dialog.CmdOnDone); ok {
							if c := cod.PendingCmd(); c != nil {
								cmds = append(cmds, c)
							}
						}
					}
					return m, tea.Batch(cmds...)
				}
			}
		}

		// Focus follows the left button only: a right or middle click must
		// not pull keyboard focus out of the editor or chat.
		if isLeftClick(msg.Button) {
			if cmd := m.handleClickFocus(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}

		// The composer textarea and image strip are router regions, so their
		// presses never reach this legacy path.

		switch m.state {
		case uiChat:
			x, y := msg.X, msg.Y
			// Adjust for chat area position
			x -= m.layout.main.Min.X
			y -= m.layout.main.Min.Y
			if msg.Button == tea.MouseLeft && !image.Pt(msg.X, msg.Y).In(m.layout.sidebar) {
				if handled, cmd := m.chat.HandleMouseDown(x, y); handled {
					m.lastClickTime = time.Now()
					if cmd != nil {
						cmds = append(cmds, cmd)
					}
				}
			}
		}

	case tea.MouseMotionMsg:
		// A router-captured press owns its drag, even across regions.
		if m.router().Drag(tea.Mouse(msg)) {
			return m, tea.Batch(cmds...)
		}

		// Hover over a migrated region replaces the legacy chat hover
		// handling for that cell. An opaque region (an open modal) also
		// claims the motion, so nothing beneath it highlights. An active
		// selection drag owns the motion instead: routing it to hover would
		// steal the drag from the chat or the textarea.
		selecting := m.chat != nil && m.chat.IsDragging()
		wantsMotion := m.mouseHover || m.dialog.HasDialogs() || m.completionsOpen
		if !selecting && wantsMotion {
			if handled, _ := m.router().Motion(tea.Mouse(msg)); handled {
				return m, tea.Batch(cmds...)
			}
		}

		// Pass mouse events to dialogs first if any are open. Anything
		// sitting under a dialog is no longer hoverable.
		if m.dialog.HasDialogs() {
			m.clearChatHover()
			m.dialog.Update(msg)
			return m, tea.Batch(cmds...)
		}

		// The @ popup owns pointer motion over its rows.
		if m.completionsOpen {
			if image.Pt(msg.X, msg.Y).In(m.completionsArea) {
				localX := msg.X - m.completionsArea.Min.X
				localY := msg.Y - m.completionsArea.Min.Y
				if m.completions.HoverAt(localX, localY) {
					m.invalidateFrames()
				}
				return m, tea.Batch(cmds...)
			}
			if m.completions.ClearHover() {
				m.invalidateFrames()
			}
		}

		// Track hover position for inline editors.
		if m.activeInline != nil {
			if selectable, ok := m.activeInline.(dialog.MouseSelectableEditor); ok &&
				selectable.HandleMouseDrag(msg.X, msg.Y) {
				return m, tea.Batch(cmds...)
			}
			if m.hoverX != msg.X || m.hoverY != msg.Y {
				m.hoverX = msg.X
				m.hoverY = msg.Y
				if clickable, ok := m.activeInline.(dialog.MouseClickableEditor); ok {
					clickable.SetHover(msg.X, msg.Y)
				}
			}
		}

		switch m.state {
		case uiChat:
			// A pressed button means this motion belongs to a selection
			// drag, not to hover. Keep the pre-existing edge-scroll and
			// drag bookkeeping and leave the hover state alone.
			if m.chat.IsDragging() {
				// Skip chat edge-scrolling when an inline editor is
				// active to prevent accidental scrolling while hovering
				// over question forms or other inline components.
				if m.activeInline == nil || m.focus != uiFocusEditor {
					// msg.Y is a screen row; the chat's height is local.
					// Comparing the two directly put the top edge at
					// screen row 0 instead of the top of the chat, so
					// upward auto-scroll never fired outside compact mode.
					localY := msg.Y - m.layout.main.Min.Y
					if localY <= 0 {
						m.chat.ScrollBy(-1)
						if !m.chat.SelectedItemInView() {
							m.chat.SelectPrev()
							m.chat.ScrollToSelected()
						}
					} else if localY >= m.chat.Height()-1 {
						m.chat.ScrollBy(1)
						if !m.chat.SelectedItemInView() {
							m.chat.SelectNext()
							m.chat.ScrollToSelected()
						}
					}
				}

				x, y := msg.X, msg.Y
				// Adjust for chat area position
				x -= m.layout.main.Min.X
				y -= m.layout.main.Min.Y
				m.chat.HandleMouseDrag(x, y)
				return m, tea.Batch(cmds...)
			}

			// No button held: this is pointer hover (only delivered in
			// AllMotion mode).
			m.handleChatHover(msg)
		}

	case tea.MouseReleaseMsg:
		// End a press the router captured (the modal, popup, pill or a
		// sidebar row) before the legacy paths see it.
		if handled, cmd := m.router().Release(tea.Mouse(msg)); handled {
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			return m, tea.Batch(cmds...)
		}

		// Pass mouse events to dialogs first if any are open.
		if m.dialog.HasDialogs() {
			m.dialog.Update(msg)
			return m, tea.Batch(cmds...)
		}

		if m.activeInline != nil {
			if selectable, ok := m.activeInline.(dialog.MouseSelectableEditor); ok {
				if handled, cmd := selectable.HandleMouseRelease(msg.X, msg.Y); handled {
					if cmd != nil {
						cmds = append(cmds, cmd)
					}
					return m, tea.Batch(cmds...)
				}
			}
		}

		switch m.state {
		case uiChat:
			x, y := msg.X, msg.Y
			// Adjust for chat area position
			x -= m.layout.main.Min.X
			y -= m.layout.main.Min.Y
			if m.chat.HandleMouseUp(x, y) && m.chat.HasHighlight() {
				cmds = append(cmds, tea.Tick(doubleClickThreshold, func(t time.Time) tea.Msg {
					if time.Since(m.lastClickTime) >= doubleClickThreshold {
						return copyChatHighlightMsg{}
					}
					return nil
				}))
			}
		}
	case common.CoalescedWheelMsg:
		// Scrolling moves the content out from under the pointer, so any
		// hover highlight and tooltip no longer describe what is visible.
		m.clearChatHover()

		// Migrated surfaces (the modal, @ popup, jump-to-end pill) get the
		// wheel first. The modal's full-screen opaque region is what keeps
		// a wheel over it from scrolling the editor or chat behind it.
		if handled, cmd := m.router().Wheel(msg.Mouse, msg.DeltaX, msg.DeltaY); handled {
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			return m, tea.Batch(cmds...)
		}

		// Pass mouse events to dialogs first if any are open. This is also
		// the fallback for a dialog that opened before the first Draw, so
		// the wheel never reaches the inline editor under the overlay.
		if m.dialog.HasDialogs() {
			m.dialog.Update(msg)
			return m, tea.Batch(cmds...)
		}

		// Route wheel events to active inline editor only when the
		// mouse is over the editor area, so scrolling over the chat
		// still scrolls the chat.
		if m.activeInline != nil && image.Pt(msg.Mouse.X, msg.Mouse.Y).In(m.layout.editor) {
			if we, ok := m.activeInline.(common.WheelScrollable); ok {
				we.HandleWheel(msg.DeltaX, msg.DeltaY)
				return m, tea.Batch(cmds...)
			}
		}

		// The @ popup scrolls its own rows without moving the selection.
		if m.completionsOpen && image.Pt(msg.Mouse.X, msg.Mouse.Y).In(m.completionsArea) {
			m.completions.ScrollBy(common.WheelLines(msg.DeltaY))
			m.invalidateFrames()
			return m, tea.Batch(cmds...)
		}

		// Otherwise handle mouse wheel for chat. The coalesced delta counts
		// raw terminal wheel units, and common.WheelLines turns each unit
		// into common.WheelScrollLines content lines. Terminals like Ghostty
		// report DeltaY=3 per physical tick (matching their native
		// scrollback), so one tick there scrolls 6 lines while a terminal
		// reporting 1 scrolls 2. There is no reliable way to identify the
		// terminal, so the delta is never normalized.
		switch m.state {
		case uiChat:
			// When sidebar is focused, route wheel events to sidebar scrolling.
			if m.focus == uiFocusSidebar {
				lines := common.WheelLines(msg.DeltaY)
				if lines != 0 {
					m.setSidebarScrollOffset(m.sidebarOffset + lines)
				}
				break
			}
			if msg.DeltaX != 0 {
				m.chat.ScrollSelectedShellHorizontal(int(msg.DeltaX))
			}
			lines := common.WheelLines(msg.DeltaY)
			if lines == 0 {
				break
			}
			m.markScrollOnly()
			m.applyChatScroll(lines)
		}
	case frameGCMsg:
		m.handleFrameGC()
	case animTickMsg:
		m.handleAnimTick(msg)
	case scrollbarHideMsg:
		if m.state == uiChat {
			m.chat.HideScrollbar(msg.seq)
		}
	case chatWarmMsg:
		// A resize has settled; warm the message cache one batch at a time
		// so the scrollbar recompute never blocks the UI thread.
		if m.state == uiChat {
			cmd, done := m.chat.WarmStep(msg.seq)
			if cmd != nil {
				cmds = append(cmds, cmd)
			} else if done {
				// Heights are cached now, so the final layout pass (scrollbar
				// reservation) is cheap.
				m.updateLayoutAndSize()
			}
		}
	case sidebarScrollbarHideMsg:
		if msg.seq == m.sidebarScrollbarSeq && m.focus != uiFocusSidebar {
			m.sidebarScrollbarVisible = false
			m.sidebarScrollbarHideArmed = 0
		}
	case spinner.TickMsg:
		if m.dialog.HasDialogs() {
			// route to dialog
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		if m.btwDockVisible() {
			if d := m.btwPanel; d != nil && d.Loading() {
				if cmd := m.handleSideQuestionAction(d.HandleMsg(msg)); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		}
		if m.state == uiChat && m.hasSession() && hasInProgressTodo(m.session.Todos) && m.todoIsSpinning {
			var cmd tea.Cmd
			m.todoSpinner, cmd = m.todoSpinner.Update(msg)
			if cmd != nil {
				m.renderPills()
				cmds = append(cmds, cmd)
			}
		}

	case tea.KeyPressMsg:
		// Any keypress dismisses the hover tooltip, matching the usual
		// tooltip convention.
		m.clearChatHover()
		if cmd := m.handleKeyPressMsg(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case tea.PasteMsg:
		if m.btwDockVisible() && m.focus == uiFocusDock && !m.dialog.HasDialogs() {
			if d := m.btwPanel; d != nil {
				if cmd := m.handleSideQuestionAction(d.HandleMsg(msg)); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
			return m, tea.Batch(cmds...)
		}
		if m.activeInline != nil && m.focus == uiFocusEditor {
			if p, ok := m.activeInline.(dialog.PasteableEditor); ok {
				if cmd := p.HandlePaste(msg); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return m, tea.Batch(cmds...)
			}
		}
		if cmd := m.handlePasteMsg(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case openEditorMsg:
		prevHeight := m.textarea.Height()
		m.textarea.SetValue(msg.Text)
		m.textarea.MoveToEnd()
		m.syncBangModeFromTextarea()
		m.reconcileComposerTokensAfterTextEdit()
		cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))
	case shellStreamMsg:
		if item := m.chat.MessageItem(msg.PendingID); item != nil {
			if shellItem, ok := item.(*chat.ShellItem); ok {
				shellItem.AppendOutput(msg.Chunk)
				m.chat.ScrollToBottom()
			}
		}
		// Continue draining the stream channel.
		if msg.streamCh != nil {
			ch := msg.streamCh
			pid := msg.PendingID
			cmds = append(cmds, func() tea.Msg {
				chunk, ok := <-ch
				if !ok {
					return nil
				}
				return shellStreamMsg{PendingID: pid, Chunk: chunk, streamCh: ch}
			})
		}
	case shellResultMsg:
		// Clear the bang cancel func — command is done.
		if m.bangCancel != nil {
			m.bangCancel()
			m.bangCancel = nil
		}
		// Complete the pending shell item if it exists, otherwise create a new one.
		completed := false
		if msg.PendingID != "" {
			if item := m.chat.MessageItem(msg.PendingID); item != nil {
				if shellItem, ok := item.(*chat.ShellItem); ok {
					shellItem.Complete(msg.Output, msg.ExitCode)
					m.chat.ScrollToBottom()
					completed = true
				}
			}
		}
		if !completed {
			item := chat.NewShellItem(m.com.Styles, msg.Command, msg.Output, msg.ExitCode)
			m.chat.AppendMessages(item)
			m.chat.ScrollToBottom()
		}
	case sidebandCommandResultMsg:
		cmds = append(cmds, m.handleSidebandCommandResult(msg)...)
	case configOptionSetMsg:
		if msg.err != nil {
			cmds = append(cmds, util.ReportError(msg.err))
			break
		}
		m.agentModel = m.com.Workspace.AgentModel()
		m.invalidateBusyCaches()
		if cmd := m.dispatchBusyRefresh(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		name := msg.label
		if name == "" {
			name = msg.value
		}
		cmds = append(cmds, util.ReportInfo("Model changed to "+name))
	case authDoneMsg:
		if msg.gen != 0 && msg.gen != m.authGen {
			break
		}
		if m.authCancel != nil {
			m.authCancel()
			m.authCancel = nil
		}
		m.authInFlight = false
		m.authMethodID = ""
		authDialog, _ := m.dialog.Dialog(dialog.AuthID).(*dialog.Auth)
		if msg.err != nil {
			if errors.Is(msg.err, context.Canceled) {
				// Cancelled from the dialog; nothing to report.
				break
			}
			if authDialog != nil {
				authDialog.SetAuthError(msg.err)
			}
			cmds = append(cmds, util.ReportError(fmt.Errorf("authentication failed: %w", msg.err)))
			break
		}
		if authDialog != nil {
			authDialog.EndAuth()
		}
		m.dialog.CloseDialog(dialog.AuthID)
		m.invalidateBusyCaches()
		if cmd := m.dispatchBusyRefresh(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		cmds = append(cmds, util.ReportInfo("Authentication complete"))
		if cmd := m.retryAfterAuth(); cmd != nil {
			cmds = append(cmds, cmd)
		} else if host, ok := m.com.Workspace.(workspace.ConfigHost); ok && len(host.ConfigOptions()) > 0 {
			if cmd := m.openModelsDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	case gitBranchUpdatedMsg:
		m.gitBranch = msg.branch
	case gitBranchFailedMsg:
		if !m.gitBranchWarned {
			m.gitBranchWarned = true
			cmds = append(cmds, util.ReportWarn("Could not read the git branch: "+util.FormatError(msg.err)))
		}
	case nerdFontsMsg:
		m.nerdFonts = bool(msg)
	case gitBranchPollMsg:
		cmds = append(cmds, m.fetchGitBranch(), m.gitBranchTicker())
	case util.InfoMsg:
		if msg.Type == util.InfoTypeError {
			slog.Error("Error reported", "error", msg.Msg)
		}
		cmds = append(cmds, m.status.Show(msg))
	case transparencyToggledMsg:
		m.isTransparent = msg.transparent
		status := "disabled"
		if msg.transparent {
			status = "enabled"
		}
		cmds = append(cmds, util.ReportInfo("Transparent background "+status))
	case util.ClearStatusMsg:
		m.status.ClearInfoMsg(msg.Seq)
	case completions.CompletionItemsLoadedMsg:
		if m.completionsOpen {
			m.completions.SetItems(msg.Files)
		}
	case uv.KittyGraphicsEvent:
		if !bytes.HasPrefix(msg.Payload, []byte("OK")) {
			slog.Warn("Unexpected Kitty graphics response",
				"response", string(msg.Payload),
				"options", msg.Options)
		}
	default:
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}

	// This logic gets triggered on any message type, but should it?
	prevPlaceholder := m.textarea.Placeholder
	switch m.focus {
	case uiFocusMain:
	case uiFocusEditor:
		// Textarea placeholder logic
		if m.creatingSession {
			m.textarea.Placeholder = "creating session…"
		} else if m.loadingSession {
			m.textarea.Placeholder = "loading session…"
		} else if m.bangMode {
			m.textarea.Placeholder = "Run a shell command"
		} else if m.isAgentBusy() {
			m.textarea.Placeholder = m.workingPlaceholder
		} else if m.mode == uiInputModePlan {
			m.textarea.Placeholder = "Let's plan"
		} else {
			m.textarea.Placeholder = m.readyPlaceholder
		}
		if !m.bangMode && m.mode != uiInputModePlan {
			switch m.permModeCached() {
			case permission.PermissionModeYolo:
				m.textarea.Placeholder = "Go crazy"
			case permission.PermissionModeSysadmin:
				m.textarea.Placeholder = "Sysadmin mode!"
			}
		}
	}
	if m.textarea.Placeholder != prevPlaceholder {
		m.invalidateFrames()
	}

	// TTL backstop: schedule an off-thread re-probe for any memoized
	// workspace state that has gone stale. Never does IO on this
	// goroutine.
	cmds = append(cmds, m.staleWorkspaceRefreshCmds()...)

	// Attachment messages arrive asynchronously from the file picker and
	// clipboard commands, so stage them here after the dialog routing above.
	if att, isAttachment := msg.(message.Attachment); isAttachment {
		if m.attachmentsLimitReached() {
			max := m.currentModelMaxAttachments()
			cmds = append(cmds, util.ReportWarn(fmt.Sprintf("Maximum attachment reached for this session (%d)", max)))
		} else if cmd := m.stageComposerAttachment(att); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	// Any update may have put a spinner on screen (new message, tool update,
	// scroll, session load); make sure the clock is running. This is the
	// sole place the clock is armed so a tick never sits inside a caller's
	// tea.Sequence.
	// Composer thumbnails are laid out by renderEditorView; drain whatever
	// the previous frame recorded.
	if m.attachments != nil {
		cmds = append(cmds, m.attachments.ImageCmds()...)
	}
	if !m.imageTickPending &&
		(m.chat.NeedsImageRender() || (m.attachments != nil && m.attachments.HasPendingImages())) {
		// An image was laid out this frame: run one follow-up update so
		// ImageCmds sees the recorded rectangles and uploads them.
		m.imageTickPending = true
		cmds = append(cmds, tea.Tick(imageRenderTickDelay, func(time.Time) tea.Msg {
			return imageRenderTickMsg{}
		}))
	}
	if m.state == uiChat {
		// Any update may have laid out a message with images that still
		// need uploading. Items report only in-flight work, so this is a
		// cheap no-op for image-free transcripts.
		cmds = append(cmds, m.chat.ImageCmds()...)
		if cmd := m.ensureAnimating(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		// Same for the chat scrollbar's auto-hide: a scroll may be applied
		// from anywhere, so the deadline is armed here instead of being
		// handed back to each call site to forward.
		if cmd := m.chat.EnsureScrollbarHide(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		// Same for the sidebar bar: pointer drags bump the sequence
		// without returning a command, so the deadline is armed here.
		if m.sidebarScrollbarVisible && m.focus != uiFocusSidebar &&
			m.sidebarScrollbarHideArmed != m.sidebarScrollbarSeq {
			m.sidebarScrollbarHideArmed = m.sidebarScrollbarSeq
			cmds = append(cmds, sidebarScrollbarHideCmd(m.sidebarScrollbarSeq))
		}
	} else {
		m.animClock.stop()
	}
	if cmd := m.endFrameUpdate(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	finalized = true
	return m, tea.Batch(cmds...)
}

// imageRenderTickMsg gives the frame that just rendered a chance to report
// its image uploads. Thumbnail rectangles are recorded during View, so the
// upload commands can only be built on the next Update.
type imageRenderTickMsg struct{}

// imageRenderTickDelay leaves one frame for the layout to be painted before
// the follow-up update drains the uploads it recorded.
const imageRenderTickDelay = 16 * time.Millisecond

// openImagePreview opens the modal preview for one image of a message. The
// image data was already decoded by the item for rendering, so opening is
// cheap; the upload itself runs in the returned command.
func (m *UI) openImagePreview(request chat.ImagePreviewMsg) tea.Cmd {
	item := m.chat.MessageItem(request.ItemID)
	if item == nil {
		return nil
	}
	previewable, ok := item.(chat.ImageHoverable)
	if !ok {
		return nil
	}
	images := previewable.PreviewImages()
	if len(images) == 0 {
		return nil
	}
	// A click ends the pointer hover: the overlay owns the screen now.
	m.clearChatHover()
	m.dialog.CloseDialog(dialog.ImagePreviewID)
	preview, cmd := dialog.NewImagePreview(m.com, images, request.Index, dialog.ImagePreviewOptions{
		Support: &m.imageSupport,
		Width:   m.caps.Columns,
		Height:  m.caps.Rows,
	})
	m.dialog.OpenDialog(preview)
	return cmd
}

// openComposerImagePreview opens the shared preview for one image in the
// composer's ordered image list. Navigation covers the other composer images.
func (m *UI) openComposerImagePreview(imageIndex int) tea.Cmd {
	if m.attachments == nil {
		return nil
	}
	ordered := m.composerImagePreviewAttachments(m.textarea.Value())
	if imageIndex < 0 || imageIndex >= len(ordered) {
		return nil
	}
	images := make([]fimage.Preview, 0, len(ordered))
	for _, att := range ordered {
		images = append(images, fimage.Preview{
			MIMEType: att.MimeType,
			Data:     att.Content,
			Name:     att.FileName,
		})
	}
	if len(images) == 0 {
		return nil
	}
	m.clearChatHover()
	m.dialog.CloseDialog(dialog.ImagePreviewID)
	preview, cmd := dialog.NewImagePreview(m.com, images, imageIndex, dialog.ImagePreviewOptions{
		Support: &m.imageSupport,
		Width:   m.caps.Columns,
		Height:  m.caps.Rows,
	})
	m.dialog.OpenDialog(preview)
	return cmd
}

// syncImageSupport refreshes the image capabilities chat items read from the
// shared ImageSupport pointer. It reports whether the set changed, so the
// caller can drop cached fallback renders.
func (m *UI) syncImageSupport() bool {
	prev := m.imageSupport
	m.imageSupport.Graphics = m.caps.SupportsKittyGraphics() || m.caps.SupportsSixelGraphics()
	if m.caps.SupportsKittyGraphics() {
		m.imageSupport.Encoding = fimage.EncodingKitty
	} else {
		m.imageSupport.Encoding = fimage.EncodingBlocks
	}
	cellW, cellH := m.caps.CellSize()
	m.imageSupport.CellSize = fimage.CellSize{Width: cellW, Height: cellH}
	_, m.imageSupport.Tmux = m.caps.Env.LookupEnv("TMUX")
	if m.attachments != nil {
		m.attachments.SetImageSupport(&m.imageSupport)
	}
	return m.imageSupport != prev
}

// chatItemOptions returns the constructor options every chat message item
// gets. The image support pointer is shared, not copied, so capability
// events apply to items that already exist.
func (m *UI) chatItemOptions() chat.ItemOptions {
	return chat.ItemOptions{ImageSupport: &m.imageSupport}
}

// animatingNeeded reports whether any spinner or live chrome timer needs the
// shared clock in the current UI state.
func (m *UI) animatingNeeded() bool {
	if m.state != uiChat {
		return false
	}
	if !m.animClock.frozen && m.chat != nil && m.chat.hasVisibleAnimation() {
		return true
	}
	return m.chromeTimersLive(m.now())
}

// ensureAnimating arms the shared clock while a visible transcript spinner
// or a live chrome elapsed timer (jobs/subagent rows, open Job Output
// dialog) needs ticks. The clock is frozen only for ghost transcript
// spinners, never for chrome timers.
func (m *UI) ensureAnimating() tea.Cmd {
	m.syncClock()
	spinner := false
	if m.chat != nil {
		spinner = m.chat.hasVisibleAnimation()
	}
	chrome := m.chromeTimersLive(m.now())
	return m.animClock.ensure(spinner, chrome)
}

// handleAnimTick advances every visible spinner by one frame and refreshes
// chrome timers when their displayed second changed. A tick that changed
// nothing visible is scroll-only so the frame cache survives; one that did
// keeps the view pinned to the bottom while following, since animated items
// can change height, and drops memoized frames so the chrome repaints. The
// Update tail re-arms the clock.
func (m *UI) handleAnimTick(msg animTickMsg) {
	if !m.animClock.accept(msg) || m.state != uiChat {
		m.markScrollOnly()
		return
	}
	changed := false
	if !m.animClock.frozen && m.chat != nil && m.chat.advanceVisible() {
		changed = true
		if m.chat.Follow() {
			m.chat.ScrollToBottom()
		}
	}
	if sig := m.chromeTimerSignature(m.now()); sig != m.chromeTimerSig {
		m.chromeTimerSig = sig
		m.invalidateFrames()
		changed = true
	}
	if !changed {
		// Nothing moved on screen, so the frame can be reused.
		m.markScrollOnly()
	}
}

// setSessionMessages sets the messages for the current session in the chat
func (m *UI) setSessionMessages(msgs []message.Message) tea.Cmd {
	var cmds []tea.Cmd
	// Build tool result map to link tool calls with their results
	msgPtrs := make([]*message.Message, len(msgs))
	for i := range msgs {
		msgPtrs[i] = &msgs[i]
	}
	toolResultMap := chat.BuildToolResultMap(msgPtrs)
	if len(msgPtrs) > 0 {
		m.lastUserMessageTime = msgPtrs[0].CreatedAt
	}

	// Add messages to chat with linked tool results
	items := make([]chat.MessageItem, 0, len(msgs)*2)
	for _, msg := range msgPtrs {
		switch msg.Role {
		case message.User:
			m.lastUserMessageTime = msg.CreatedAt
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.com.Workspace.WorkingDir(), m.chatItemOptions())...)
		case message.Assistant:
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.com.Workspace.WorkingDir(), m.chatItemOptions())...)
			if chat.ShouldShowAssistantInfo(msg) {
				infoItem := chat.NewAssistantInfoItem(m.com.Styles, msg, m.com.Config(), time.Unix(m.lastUserMessageTime, 0))
				items = append(items, infoItem)
			}
		default:
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.com.Workspace.WorkingDir(), m.chatItemOptions())...)
		}
	}

	m.setMessagePlanFlags(items)

	// If the user switches between sessions while the agent is working we
	// want to make sure the animations are shown. Gate on the agent actually
	// being busy: a session that was killed mid-generation can persist an
	// assistant message with no Finish part, which still reports Spinning()
	// even though nothing is running. Allowing the clock for it here would
	// leave a ghost "working" spinner (and a second one alongside any tool
	// spinner) after the session is reloaded. Messages arriving for the
	// session re-enable the clock.
	m.animClock.frozen = !m.isAgentBusy()

	if cmd := m.chat.SetMessages(items...); cmd != nil {
		cmds = append(cmds, cmd)
	}
	// Compaction cards are session state, not stored messages, so rebuild
	// them after the transcript and before the pending spinner, which owns
	// the bottom of the view for the rest of the turn.
	m.chat.SyncCompactions(m.compactionStates())
	// SetMessages rebuilds the items from stored messages, which cannot
	// include the placeholder. Put it back when this session is still
	// waiting on one, so switching away and back does not lose the
	// spinner for the rest of the turn.
	if m.syncPendingItem() {
		m.animClock.frozen = false
	}
	m.chat.SelectLast()
	return tea.Sequence(cmds...)
}

// forEachToolItem visits every tool item in items.
func forEachToolItem(items []chat.MessageItem, visit func(chat.ToolMessageItem)) {
	for _, item := range items {
		tool, ok := item.(chat.ToolMessageItem)
		if !ok {
			continue
		}
		visit(tool)
	}
}

// setMessagePlanFlags marks assistant message items as plan-agent output
// while the UI is in plan mode, so their streaming content renders as the
// open plan card. Finished non-plan messages ignore the flag, so reloading
// an old session in plan mode never grows spurious cards.
func (m *UI) setMessagePlanFlags(items []chat.MessageItem) {
	if m.mode != uiInputModePlan {
		return
	}
	for _, item := range items {
		if a, ok := item.(*chat.AssistantMessageItem); ok {
			a.SetPlanAgent(true)
		}
	}
}

// appendSessionMessage appends a new message to the current session in the chat
// if the message is a tool result it will update the corresponding tool call message
func (m *UI) appendSessionMessage(msg message.Message) tea.Cmd {
	var cmds []tea.Cmd

	// The real message carries its own spinner from here on.
	if msg.Role == message.Assistant && m.pending.sessionID == msg.SessionID {
		m.handOffPendingTurn()
	}
	defer m.syncPendingItem()

	existing := m.chat.MessageItem(msg.ID)
	if existing != nil {
		// message already exists, skip
		return nil
	}

	switch msg.Role {
	case message.User:
		if m.takeLiveBangRun(msg) {
			return nil
		}
		m.clearAutoRecapOnActivity(msg.SessionID)
		m.lastUserMessageTime = msg.CreatedAt
		items := chat.ExtractMessageItems(m.com.Styles, &msg, nil, m.com.Workspace.WorkingDir(), m.chatItemOptions())
		m.chat.AppendMessages(items...)
		m.chat.ScrollToBottom()
	case message.Assistant:
		items := chat.ExtractMessageItems(m.com.Styles, &msg, nil, m.com.Workspace.WorkingDir(), m.chatItemOptions())
		m.setMessagePlanFlags(items)
		m.chat.AppendMessages(items...)
		if m.chat.Follow() {
			m.chat.ScrollToBottom()
		}
		if chat.ShouldShowAssistantInfo(&msg) {
			infoItem := chat.NewAssistantInfoItem(m.com.Styles, &msg, m.com.Config(), time.Unix(m.lastUserMessageTime, 0))
			m.chat.AppendMessages(infoItem)
			if m.chat.Follow() {
				m.chat.ScrollToBottom()
			}
		}
	case message.Tool:
		for _, tr := range msg.ToolResults() {
			toolItem := m.chat.MessageItem(tr.ToolCallID)
			if toolItem == nil {
				// we should have an item!
				continue
			}
			if toolMsgItem, ok := toolItem.(chat.ToolMessageItem); ok {
				toolMsgItem.SetResult(&tr)
				if m.chat.Follow() {
					m.chat.ScrollToBottom()
				}
			}
		}
	}
	return tea.Sequence(cmds...)
}

// takeLiveBangRun reports whether msg is the stored copy of a bang command
// this UI ran, and so already shows live, and if so stops waiting for it.
func (m *UI) takeLiveBangRun(msg message.Message) bool {
	cmds := msg.ShellCommands()
	if len(cmds) == 0 {
		return false
	}
	run := bangRun{msg.SessionID, cmds[0].Command}
	if m.liveBangRuns[run] == 0 {
		return false
	}
	m.liveBangRuns[run]--
	return true
}

// isLeftClick reports whether a click should activate a control or move
// focus. Synthetic click messages without a button are treated as left, but
// right and middle clicks never activate anything.
func isLeftClick(button tea.MouseButton) bool {
	return button == tea.MouseLeft || button == tea.MouseNone
}

func (m *UI) handleClickFocus(msg tea.MouseClickMsg) (cmd tea.Cmd) {
	switch {
	case m.state != uiChat:
		return nil
	case m.focus != uiFocusSidebar && !m.btwDockVisible() && image.Pt(msg.X, msg.Y).In(m.layout.sidebar) && m.sidebarScrollable:
		m.focus = uiFocusSidebar
		m.textarea.Blur()
		m.chat.Blur()
		return nil
	case m.focus != uiFocusEditor && image.Pt(msg.X, msg.Y).In(m.layout.editor):
		if m.activeInline != nil {
			m.focusActiveInline(uiFocusEditor)
		} else {
			m.focus = uiFocusEditor
			cmd = m.textarea.Focus()
			m.chat.Blur()
		}
		m.sidebarScrollbarVisible = false
	case m.focus != uiFocusMain && image.Pt(msg.X, msg.Y).In(m.layout.main):
		if m.activeInline != nil {
			m.focusActiveInline(uiFocusMain)
		} else {
			m.focus = uiFocusMain
			m.textarea.Blur()
			m.chat.Focus()
		}
		m.sidebarScrollbarVisible = false
	}
	return cmd
}

// focusActiveInline moves focus between an inline editor and the chat while
// preserving the editor and reconciling any collapsed layout.
func (m *UI) focusActiveInline(focus uiFocusState) {
	if m.activeInline == nil {
		return
	}

	m.focus = focus
	m.textarea.Blur()
	switch focus {
	case uiFocusEditor:
		m.activeInline.SetFocused(true)
		if m.chat != nil {
			m.chat.Blur()
		}
	case uiFocusMain:
		m.activeInline.SetFocused(false)
		if m.chat != nil {
			m.chat.Focus()
			m.chat.SetSelected(m.chat.Len() - 1)
		}
	}

	if m.status != nil && m.chat != nil {
		m.updateLayoutAndSize()
	}
}

// updateSessionMessage updates an existing message in the current session in
// the chat when an assistant message is updated it may include updated tool
// calls as well that is why we need to handle creating/updating each tool call
// message too.
func (m *UI) updateSessionMessage(msg message.Message) tea.Cmd {
	// A message update means work is active; the animation clock may have
	// been frozen by a non-busy session reload (ghost-spinner guard).
	m.animClock.frozen = false
	var cmds []tea.Cmd
	existingItem := m.chat.MessageItem(msg.ID)

	if existingItem != nil {
		if assistantItem, ok := existingItem.(*chat.AssistantMessageItem); ok {
			assistantItem.SetMessage(&msg)
			assistantItem.SetPlanAgent(m.mode == uiInputModePlan)
		}
	}

	shouldRenderAssistant := chat.ShouldRenderAssistantMessage(&msg)
	// If the message of the assistant does not have any response just tool
	// calls we need to remove it, but keep the info item per finished turn
	// renders so the footer (model/provider/duration) remains visible.
	if !shouldRenderAssistant && len(msg.ToolCalls()) > 0 && existingItem != nil {
		m.chat.RemoveMessage(msg.ID)
	}

	// The info item shows for every turn with a Prism-routed model, and
	// for the final turn of the prompt. It is removed again when the
	// turn no longer qualifies (e.g. a retry reset the stream).
	if infoItem := m.chat.MessageItem(chat.AssistantInfoID(msg.ID)); chat.ShouldShowAssistantInfo(&msg) {
		if infoItem == nil {
			newInfoItem := chat.NewAssistantInfoItem(m.com.Styles, &msg, m.com.Config(), time.Unix(m.lastUserMessageTime, 0))
			m.chat.AppendMessages(newInfoItem)
		}
	} else if infoItem != nil {
		m.chat.RemoveMessage(chat.AssistantInfoID(msg.ID))
	}

	// Index the results up front so a call created by this update can be
	// born finished: parts may list the result before the call, and a
	// result can land in the same update that first carries its call.
	results := make(map[string]message.ToolResult, len(msg.ToolResults()))
	for _, tr := range msg.ToolResults() {
		results[tr.ToolCallID] = tr
	}

	m.chat.RemoveStaleToolCalls(msg.ID, msg.ToolCalls())

	var items []chat.MessageItem
	for _, tc := range msg.ToolCalls() {
		existingToolItem := m.chat.MessageItem(tc.ID)
		if toolItem, ok := existingToolItem.(chat.ToolMessageItem); ok {
			existingToolCall := toolItem.ToolCall()
			// only update if finished state changed or input changed
			// to avoid clearing the cache
			if (tc.Finished && !existingToolCall.Finished) || tc.Input != existingToolCall.Input {
				toolItem.SetToolCall(tc)
			}
			continue
		}
		var result *message.ToolResult
		if tr, ok := results[tc.ID]; ok {
			res := tr
			result = &res
		}
		items = append(items, chat.NewToolMessageItem(m.com.Styles, msg.ID, tc, result, false, m.com.Workspace.WorkingDir()))
	}

	m.chat.AppendMessages(items...)

	// The incremental path used to update tool calls only, so a streamed
	// call never received its result and kept spinning after the tool
	// finished. Apply every result to its card; SetResult takes a copy so
	// the card does not alias the loop variable.
	for _, tr := range msg.ToolResults() {
		toolItem, ok := m.chat.MessageItem(tr.ToolCallID).(chat.ToolMessageItem)
		if !ok {
			continue
		}
		// A card created above already carries this result.
		if existing := toolItem.Result(); existing != nil && *existing == tr {
			continue
		}
		result := tr
		toolItem.SetResult(&result)
	}
	if m.chat.Follow() {
		m.chat.ScrollToBottom()
		m.chat.SelectLast()
	}

	return tea.Sequence(cmds...)
}

func (m *UI) handleDialogMsg(msg tea.Msg) tea.Cmd {
	var cmds []tea.Cmd
	action := m.dialog.Update(msg)
	if action == nil {
		return tea.Batch(cmds...)
	}

	switch msg := action.(type) {
	// Generic dialog messages
	case dialog.ActionMessageAction:
		if cmd := m.handleMessageAction(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionConfirmRewind:
		m.dialog.CloseDialog(dialog.RewindConfirmID)
		if cmd := m.rewindSessionTo(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionClose:
		if m.dialog.ContainsDialog(dialog.FilePickerID) {
			defer fimage.ResetCache()
		}
		switch front := m.dialog.DialogLast().(type) {
		case *dialog.Recap:
			m.recapDialogGen++
		case *dialog.SideQuestion:
			m.persistBtwThread(front.SessionID(), front)
			m.btwPanel = nil
			m.btwDock = false
			m.btwFullscreen = false
			if cmd := m.cancelBtwInflight(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}

		m.dialog.CloseFrontDialog()

		if m.focus == uiFocusEditor {
			cmds = append(cmds, m.textarea.Focus())
		}
	case dialog.ActionCmd:
		if msg.Cmd != nil {
			cmds = append(cmds, msg.Cmd)
		}

	// Session dialog messages.
	case dialog.ActionSelectSession:
		m.dialog.CloseDialog(dialog.SessionsID)
		cmds = append(cmds, m.beginSessionLoad(msg.Session.ID))

	// Open dialog message.
	case dialog.ActionOpenDialog:
		m.dialog.CloseDialog(dialog.CommandsID)
		if cmd := m.openDialog(msg.DialogID); cmd != nil {
			cmds = append(cmds, cmd)
		}

	// Command dialog messages.
	case dialog.ActionToggleYoloMode:
		if m.mode == uiInputModePlan {
			// Same as Ctrl+Y in plan mode: YOLO only exists as YOLO
			// coding, so activating it leaves plan mode.
			if cmd := m.switchPlanToYolo(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		} else if m.sidebandPermissionPresetsActive() {
			m.syncSidebandPermissionPresentation()
			cmds = append(cmds, m.toggleSidebandYoloPresetAndReport(m.currentSessionID(), "Yolo mode disabled"))
		} else {
			cmds = append(cmds, m.toggleModeAndReport(permission.PermissionModeYolo))
		}
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleSysadminMode:
		if m.sidebandPermissionPresetsActive() {
			// Sideband presets own permission policy; sysadmin's
			// never-ask/never-refuse semantics are merged into the
			// danger-full-access preset and must not route through ACP
			// session/set_mode.
			m.dialog.CloseDialog(dialog.CommandsID)
			m.dialog.CloseDialog(dialog.PermissionModeID)
			cmds = append(cmds, util.ReportInfo("Sysadmin mode is unified with the Full access permission preset."))
			break
		}
		cmds = append(cmds, m.toggleModeAndReport(permission.PermissionModeSysadmin))
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionSetPermissionMode:
		m.dialog.CloseDialog(dialog.CommandsID)
		m.dialog.CloseDialog(dialog.PermissionModeID)
		cmds = append(cmds, m.setPermissionModeAndReport(msg.Mode))
	case dialog.ActionSetPermissionPreset:
		m.dialog.CloseDialog(dialog.CommandsID)
		m.dialog.CloseDialog(dialog.PermissionModeID)
		cmds = append(cmds, m.setPermissionPresetAndReport(msg.SessionID, msg.PresetID, msg.Name))
	case dialog.ActionOpenReasoningEffort:
		m.dialog.CloseDialog(dialog.CommandsID)
		if cmd := m.openReasoningEffortDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionSelectNotificationStyle:
		cfg := m.com.Config()
		if cfg != nil && cfg.Options != nil {
			cfg.Options.Notifications = msg.Style
			if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.notifications", msg.Style); err != nil {
				cmds = append(cmds, util.ReportError(err))
			} else {
				cmds = append(cmds, util.CmdHandler(util.NewInfoMsg("Notifications set to: "+msg.Style)))
			}
			// Reinitialize notification backend with new style.
			m.notifyBackend = selectNotificationBackend(m.caps, cfg)
		}
		m.dialog.CloseDialog(dialog.NotificationsID)
	case dialog.ActionNewSession:
		if m.isAgentBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before starting a new session..."))
			break
		}
		if cmd := m.newSession(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionForkSession:
		cmds = append(cmds, m.forkSession())
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionSteerPrompt:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.steerComposerPrompt())
	case dialog.ActionClearQueue:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.clearQueueActionCmd())
	case dialog.ActionQueueEdit:
		m.dialog.CloseDialog(dialog.QueueEditID)
		cmds = append(cmds, m.queueItemUpdateCmd(msg.ItemID, workspace.QueueActionEdit, msg.Content))
	case dialog.ActionToggleHelp:
		m.dialog.CloseDialog(dialog.CommandsID)
		if cmd := m.openHelpDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionExternalEditor:
		if m.isAgentBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is working, please wait..."))
			break
		}
		editorValue := m.textarea.Value()
		if m.bangMode {
			editorValue = "!" + editorValue
		}
		cmds = append(cmds, m.openEditor(editorValue))
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleCompactMode:
		cmds = append(cmds, m.toggleCompactMode())
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionTogglePills:
		if cmd := m.togglePillsExpanded(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleTransparentBackground:
		// Flip what is on screen rather than the config value.
		newValue := !m.isTransparent
		ws := m.com.Workspace
		cmds = append(cmds, func() tea.Msg {
			if ws.Config() == nil {
				return util.ReportError(errors.New("configuration not found"))()
			}
			if err := ws.SetConfigField(config.ScopeGlobal, "options.tui.transparent", newValue); err != nil {
				return util.ReportError(err)()
			}
			return transparencyToggledMsg{transparent: newValue}
		})
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionSwitchTheme:
		themeName := msg.Theme
		newStyles, err := styles.LoadTheme(themeName)
		if err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}
		if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.tui.active_theme", themeName); err != nil {
			if m.preThemeStyles != nil {
				m.applyTheme(*m.preThemeStyles)
				m.preThemeStyles = nil
			}
			cmds = append(cmds, util.ReportError(err))
			break
		}
		m.applyTheme(newStyles)
		m.preThemeStyles = nil
		cmds = append(cmds, util.ReportInfo("Theme switched to "+themeName))
		m.dialog.CloseDialog(dialog.ThemeID)
	case dialog.ActionPreviewTheme:
		if newStyles, err := styles.LoadTheme(msg.Theme); err == nil {
			m.previewTheme(newStyles)
		}
	case dialog.ActionRevertThemePreview:
		if m.preThemeStyles != nil {
			m.applyTheme(*m.preThemeStyles)
			m.preThemeStyles = nil
		}
		m.dialog.CloseDialog(dialog.ThemeID)
	case dialog.ActionPreviewThemePalette:
		if newStyles, err := styles.LoadPaletteTheme(msg.Base, msg.Palette); err == nil {
			m.previewTheme(newStyles)
		}
	case dialog.ActionSaveThemePalette:
		// The theme is stored under its own name; Base only identifies the
		// built-in palette its colors are derived from.
		themeName := msg.Name
		if themeName == "" {
			themeName = msg.Base
		}

		// Write the file before touching the UI so a failed save never
		// leaves colors applied that did not reach disk.
		savePath, err := styles.ThemePath(themeName)
		if err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}
		tf := &styles.ThemeFile{Base: msg.Base, Palette: msg.Palette}
		if err := styles.SaveThemeFile(savePath, tf); err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}

		// Only take over the whole UI when the saved theme is the active
		// one (or the implicit default). Otherwise the preview backup
		// stays intact so esc restores the user's real theme instead of
		// leaving the edited colors applied until restart.
		activeTheme := common.ThemeNameFromConfig(m.com.Config())
		isActive := strings.EqualFold(activeTheme, themeName)
		if activeTheme == "" {
			isActive = strings.EqualFold(themeName, "charmtone-panther")
		}
		if isActive {
			newStyles, err := styles.LoadTheme(themeName)
			if err != nil {
				cmds = append(cmds, util.ReportError(err))
				break
			}
			m.applyTheme(newStyles)
			m.preThemeStyles = nil
		}
		cmds = append(cmds, util.ReportInfo("Theme saved"))
		m.dialog.CloseDialog(dialog.ThemeEditorID)
		if td, ok := m.dialog.Dialog(dialog.ThemeID).(*dialog.Theme); ok {
			td.RefreshThemes(themeName)
		}
	case dialog.ActionEditTheme:
		m.openThemeEditorDialog(msg.Name)
	case dialog.ActionRevertThemePalette:
		if m.preThemeStyles != nil {
			m.applyTheme(*m.preThemeStyles)
			m.preThemeStyles = nil
		}
		m.dialog.CloseDialog(dialog.ThemeEditorID)
	case dialog.ActionRevertOverriddenTheme:
		// Drop any user override layered on top of the built-in: the
		// shadowing theme file and the config palette entry.
		if path, err := styles.FindThemeFile(msg.Name); err == nil {
			if err := os.Remove(path); err != nil {
				cmds = append(cmds, util.ReportError(fmt.Errorf("revert theme: %w", err)))
				break
			}
		}
		// If the reverted theme is the active one, re-apply the pristine
		// built-in so the change is visible immediately.
		if strings.EqualFold(common.ThemeNameFromConfig(m.com.Config()), msg.Name) {
			if newStyles, err := styles.LoadTheme(msg.Name); err == nil {
				m.applyTheme(newStyles)
				// A preview snapshot holds the styles from before the
				// revert; esc must not bring them back.
				m.preThemeStyles = nil
			}
		}
		cmds = append(cmds, util.ReportInfo("Reverted "+msg.Name+" to its built-in colors"))
		m.dialog.CloseDialog(dialog.ThemeID)
		m.openThemeDialog()
	case dialog.ActionCreateTheme:
		base := msg.Base
		if base == "" {
			base = "charmtone-panther"
		}
		name := msg.Name
		exported, err := styles.ExportResolvedPalette(base)
		if err != nil {
			// Fall back to the default theme when the base theme is no
			// longer resolvable (e.g. a user theme that was since deleted).
			base = "charmtone-panther"
			exported, err = styles.ExportResolvedPalette(base)
			if err != nil {
				cmds = append(cmds, util.ReportError(err))
				break
			}
		}
		savePath, err := styles.ThemePath(name)
		if err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}
		// ExportResolvedPalette already pins Base to the built-in root the
		// palette was resolved from. Keep it so the new theme stays
		// loadable even if a user theme used as the source is later
		// deleted or renamed.
		if err := styles.SaveThemeFile(savePath, exported); err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}
		if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.tui.active_theme", name); err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}
		cmds = append(cmds, util.ReportInfo("Created new theme: "+name))
		m.dialog.CloseDialog(dialog.ThemeNewID)
		m.dialog.CloseDialog(dialog.ThemeID)
		m.openThemeEditorDialog(name)
	case dialog.ActionRenameTheme:
		oldName := msg.OldName
		newName := strings.ToLower(msg.NewName)
		oldPath, newPath, err := styles.RenameThemeFile(oldName, newName)
		if err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}
		cfg := m.com.Config()
		if cfg != nil && cfg.Options != nil && cfg.Options.TUI != nil && strings.EqualFold(cfg.Options.TUI.ActiveTheme, oldName) {
			if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.tui.active_theme", newName); err != nil {
				if rollbackErr := os.Rename(newPath, oldPath); rollbackErr != nil {
					slog.Error("Failed to roll back theme rename", "error", rollbackErr)
				}
				cmds = append(cmds, util.ReportError(err))
				break
			}
		}
		cmds = append(cmds, util.ReportInfo("Renamed theme "+oldName+" to "+newName))
		m.dialog.CloseDialog(dialog.ThemeID)
		m.openThemeDialog()
	case dialog.ActionDeleteTheme:
		if err := styles.DeleteThemeFile(msg.Name); err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}
		// If the deleted theme was active, reset to the default theme.
		if strings.EqualFold(common.ThemeNameFromConfig(m.com.Config()), msg.Name) {
			if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.tui.active_theme", "charmtone-panther"); err != nil {
				cmds = append(cmds, util.ReportError(err))
				break
			}
			newStyles, err := styles.LoadTheme("charmtone-panther")
			if err != nil {
				cmds = append(cmds, util.ReportError(err))
				break
			}
			m.applyTheme(newStyles)
			m.preThemeStyles = nil
		}
		cmds = append(cmds, util.ReportInfo("Deleted theme "+msg.Name))
		m.dialog.CloseDialog(dialog.ThemeID)
		m.openThemeDialog()
	case dialog.ActionToggleMouseSupport:
		cfg := m.com.Config()
		if cfg == nil {
			cmds = append(cmds, util.ReportError(errors.New("configuration not found")))
			break
		}
		// Flip the field on the main update path so it never races with
		// View() reading m.mouseEnabled from a background command's
		// goroutine; only the (possibly slow) config write is deferred.
		mouseEnabled := cfg.Options == nil || cfg.Options.TUI.Mouse == nil || *cfg.Options.TUI.Mouse
		newValue := !mouseEnabled
		m.mouseEnabled = newValue
		cmds = append(cmds, func() tea.Msg {
			if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.tui.mouse", newValue); err != nil {
				return util.ReportError(err)()
			}

			status := "disabled"
			if newValue {
				status = "enabled"
			}
			return util.NewInfoMsg("Mouse support " + status)
		})
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionQuit:
		m.quitting = true
		cmds = append(cmds, tea.Quit)
	case dialog.ActionMCPConfigToggle:
		cmds = append(cmds, m.applyMCPConfigToggle(msg))
	case dialog.ActionMCPConfigDelete:
		cmds = append(cmds, m.applyMCPConfigDelete(msg))
	case dialog.ActionMCPConfigSave:
		cmds = append(cmds, m.applyMCPConfigSave(msg))
	case dialog.ActionInitializeProject:
		if m.isAgentBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before summarizing session..."))
			break
		}
		cmds = append(cmds, m.initializeProject())
		m.dialog.CloseDialog(dialog.CommandsID)

	case dialog.ActionSelectConfigOption:
		cmds = append(cmds, m.handleSelectConfigOption(msg))
	case dialog.ActionAuthenticate:
		cmds = append(cmds, m.authenticate(msg.MethodID))
	case dialog.ActionCancelAuth:
		cmds = append(cmds, m.cancelAuth())
	case dialog.ActionPermissionResponse:
		resolved := true
		if msg.OptionID != "" {
			// The agent told us what its options mean; send its exact ID
			// instead of collapsing the choice back to allow/deny.
			resolved = m.com.Workspace.PermissionSelectOption(msg.Permission, msg.OptionID)
		} else {
			switch msg.Action {
			case dialog.PermissionAllow:
				resolved = m.com.Workspace.PermissionGrant(msg.Permission)
			case dialog.PermissionAllowForSession:
				resolved = m.com.Workspace.PermissionGrantPersistent(msg.Permission)
			case dialog.PermissionDeny:
				resolved = m.com.Workspace.PermissionDeny(msg.Permission)
			}
		}
		m.dialog.CloseDialog(dialog.PermissionsID)
		if !resolved {
			cmds = append(cmds, util.ReportWarn("That permission request was already resolved or expired."))
		}
		m.showNextQueuedPermission()

	case dialog.ActionFilePickerSelected:
		cmds = append(cmds, tea.Sequence(
			msg.Cmd(),
			func() tea.Msg {
				m.dialog.CloseDialog(dialog.FilePickerID)
				return nil
			},
			func() tea.Msg {
				fimage.ResetCache()
				return nil
			},
		))

	case dialog.ActionCopyLastResponse:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.copyLastResponse())
	case dialog.ActionExportTranscript:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.exportTranscript())
	case dialog.ActionShowSessionStatus:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.sessionStatusInfo())
	case dialog.ActionShowUsage:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.usageInfo())
	case dialog.ActionAttachImage:
		// The palette path and ctrl+f share the picker, so both respect the
		// same image-capability gate.
		m.dialog.CloseDialog(dialog.CommandsID)
		if cmd := m.openFilesDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionGoalControl:
		m.dialog.CloseDialog(dialog.CommandsID)
		m.dialog.CloseDialog(dialog.GoalID)
		if cmd := m.controlGoal(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionOpenSubagentPrompt:
		m.openSubagentPrompt(msg.ParentSessionID, msg.Subagent)
	case dialog.ActionSubagentPrompt:
		if cmd := m.submitSubagentPrompt(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionOpenBackgroundJobs:
		m.dialog.CloseDialog(dialog.CommandsID)
		if cmd := m.startBackgroundJobsPicker(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionOpenAgents:
		m.dialog.CloseDialog(dialog.CommandsID)
		if cmd := m.startAgentsPicker(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionOpenBackgroundJob:
		m.dialog.CloseDialog(dialog.PickerID)
		if cmd := m.openBackgroundJobByID(msg.JobID); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionOpenSubagent:
		m.dialog.CloseDialog(dialog.PickerID)
		if cmd := m.openSubagentByID(msg.SessionID); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionOpenRenameSession:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.openRenameSessionDialog())
	case dialog.ActionRenameSession:
		m.dialog.CloseDialog(dialog.RenameSessionID)
		cmds = append(cmds, m.renameSession(msg.Title))
	case dialog.ActionInsertCommand:
		// A command the agent advertises is inserted into the composer,
		// never sent: the agent owns execution and may want input hints
		// the frontend cannot produce.
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.insertAgentCommand(msg.Text))
	case dialog.ActionTogglePlanMode:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.togglePlanModeAction())
	case dialog.ActionRecapSession:
		m.dialog.CloseDialog(dialog.CommandsID)
		if cmd := m.openRecapDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionRecapApplyTitle:
		m.dialog.CloseDialog(dialog.RecapID)
		m.recapDialogGen++
		if cmd := m.applyRecapTitle(msg.Title); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionRecapCopy:
		if strings.TrimSpace(msg.Text) != "" {
			cmds = append(cmds, common.CopyToClipboard(msg.Text, "Recap copied to clipboard"))
		}
	case dialog.ActionRecapRetry:
		if cmd := m.retryRecap(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionSideQuestion:
		m.dialog.CloseDialog(dialog.CommandsID)
		if cmd := m.openSideQuestionPanel(""); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionSideQuestionAsk, dialog.ActionSideQuestionCancel,
		dialog.ActionSideQuestionInsert, dialog.ActionSideQuestionCopy,
		dialog.ActionSideQuestionReset, dialog.ActionSideQuestionFullscreen:
		if cmd := m.handleSideQuestionAction(action); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionCompactConversation:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.compactConversation())
	case dialog.ActionShowAgentIdentity:
		// The report is a local note; the agent is not involved.
		m.dialog.CloseDialog(dialog.CommandsID)
		if cmd := m.showAgentIdentity(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionRunCustomCommand:
		if len(msg.Arguments) > 0 && msg.Args == nil {
			m.dialog.CloseFrontDialog()
			argsDialog := dialog.NewArguments(
				m.com,
				"Custom Command Arguments",
				"",
				msg.Arguments,
				msg, // Pass the action as the result
			)
			m.dialog.OpenDialog(argsDialog)
			break
		}
		content := msg.Content
		if msg.Args != nil {
			content = commands.SubstituteArgs(content, msg.Args)
		}
		cmds = append(cmds, m.sendMessage(content))
		m.dialog.CloseFrontDialog()
	default:
		cmds = append(cmds, util.CmdHandler(msg))
	}

	return tea.Batch(cmds...)
}

// fetchGitBranch reads the workspace's checked-out branch off the render
// path. A failed read keeps whatever the last poll reported.
func (m *UI) fetchGitBranch() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), gitBranchFetchTimeout)
		defer cancel()
		branch, err := m.com.Workspace.GitBranch(ctx)
		if err != nil {
			slog.Warn("Failed to read the git branch", "error", err)
			return gitBranchFailedMsg{err: err}
		}
		return gitBranchUpdatedMsg{branch: branch}
	}
}

// gitBranchTicker schedules the next git branch poll.
func (m *UI) gitBranchTicker() tea.Cmd {
	return tea.Tick(gitBranchPollInterval, func(time.Time) tea.Msg {
		return gitBranchPollMsg{}
	})
}

// handleSelectConfigOption sets an agent-advertised configuration option,
// such as the model, and refreshes the memoized model info.
func (m *UI) handleSelectConfigOption(msg dialog.ActionSelectConfigOption) tea.Cmd {
	m.dialog.CloseDialog(dialog.ModelsID)

	host, ok := m.com.Workspace.(workspace.ConfigHost)
	if !ok {
		return util.ReportError(errors.New("the connected agent does not support configuration options"))
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := host.SetConfigOption(ctx, msg.OptionID, msg.Value); err != nil {
			return configOptionSetMsg{optionID: msg.OptionID, value: msg.Value, err: err}
		}
		label := msg.Value
		for _, option := range host.ConfigOptions() {
			if option.ID == msg.OptionID {
				label = option.CurrentValue().Label
				break
			}
		}
		return configOptionSetMsg{optionID: msg.OptionID, value: msg.Value, label: label}
	}
}

func (m *UI) handleKeyPressMsg(msg tea.KeyPressMsg) tea.Cmd {
	var cmds []tea.Cmd

	handleGlobalKeys := func(msg tea.KeyPressMsg) bool {
		switch {
		case key.Matches(msg, m.keyMap.Help):
			if cmd := m.openHelpDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return true
		case key.Matches(msg, m.keyMap.Commands):
			if cmd := m.openCommandsDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return true
		case key.Matches(msg, m.keyMap.Models):
			if cmd := m.openModelsDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return true
		case key.Matches(msg, m.keyMap.Sessions):
			if cmd := m.openSessionsDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return true
		case key.Matches(msg, m.keyMap.Chat.Details) && m.isCompact:
			m.toggleSessionDetails()
			return true
		case key.Matches(msg, m.keyMap.Chat.ToggleSidebar):
			if m.canToggleSidebar() {
				cmds = append(cmds, m.toggleCompactMode())
				return true
			}
		case key.Matches(msg, m.keyMap.Chat.EndFollow):
			if m.state == uiChat && m.hasSession() {
				m.chat.ScrollToBottomAndSelectLast()
				return true
			}
		case key.Matches(msg, m.keyMap.Chat.TogglePills):
			if m.state == uiChat && m.hasSession() {
				if cmd := m.togglePillsExpanded(); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return true
			}
		case key.Matches(msg, m.keyMap.Chat.PillLeft):
			if m.state == uiChat && m.hasSession() && m.pillsExpanded && m.focus != uiFocusEditor {
				if cmd := m.switchPillSection(-1); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return true
			}
		case key.Matches(msg, m.keyMap.Chat.PillRight):
			if m.state == uiChat && m.hasSession() && m.pillsExpanded && m.focus != uiFocusEditor {
				if cmd := m.switchPillSection(1); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return true
			}
		case key.Matches(msg, m.keyMap.Suspend):
			if m.isAgentBusy() {
				cmds = append(cmds, util.ReportWarn("Agent is busy, please wait..."))
				return true
			}
			cmds = append(cmds, tea.Suspend)
			return true
		case key.Matches(msg, m.keyMap.ToggleYolo):
			if m.mode == uiInputModePlan {
				// YOLO has no meaning while planning; activating it
				// switches straight to YOLO coding.
				if cmd := m.switchPlanToYolo(); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return true
			}
			if m.sidebandPermissionPresetsActive() {
				m.syncSidebandPermissionPresentation()
				if cmd := m.toggleSidebandYoloPresetAndReport(m.currentSessionID(), "Yolo mode disabled"); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return true
			}
			if m.toggleMode(permission.PermissionModeYolo) {
				cmds = append(cmds, util.CmdHandler(util.InfoMsg{Type: util.InfoTypeYolo, Msg: yoloModeBannerMsg}))
			} else {
				cmds = append(cmds, util.ReportInfo("Yolo mode disabled"))
			}
			return true
		}
		return false
	}

	if m.dialog.ContainsDialog(dialog.SideQuestionID) && key.Matches(msg, m.keyMap.Quit) {
		// Ctrl+C cancels an in-flight side question (or closes the panel);
		// it must not open the quit confirmation while the panel is open.
		return m.handleDialogMsg(msg)
	}

	if m.btwDockVisible() && !m.dialog.HasDialogs() &&
		(m.focus == uiFocusDock || m.btwFullscreen) && key.Matches(msg, m.keyMap.Quit) {
		// Ctrl+C in BTW focus only cancels or closes the side question; it
		// must not raise the quit confirmation over the dock.
		if cmd, handled := m.handleBtwDockKeys(msg); handled {
			return cmd
		}
	}

	if key.Matches(msg, m.keyMap.Quit) && !m.dialog.ContainsDialog(dialog.QuitID) {
		// Always handle quit keys first
		if cmd := m.openQuitDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}

		return tea.Batch(cmds...)
	}

	// Route all messages to dialog if one is open.
	if m.dialog.HasDialogs() {
		return m.handleDialogMsg(msg)
	}

	// The dock owns typing only while it has focus (or while its full-screen
	// scene is open). Otherwise keys continue to the composer, chat, sidebar
	// and global shortcuts below.
	if cmd, handled := m.handleBtwDockKeys(msg); handled {
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
		return tea.Batch(cmds...)
	}

	// Tab always toggles focus between editor and chat, even when
	// an inline editor is active. This lets users collapse the
	// question form to view chat.
	if m.activeInline != nil && key.Matches(msg, m.keyMap.Tab) {
		if m.focus == uiFocusEditor {
			m.focusActiveInline(uiFocusMain)
		} else {
			m.focusActiveInline(uiFocusEditor)
		}
		return tea.Batch(cmds...)
	}

	// Route keys to active inline editor if one is showing.
	if m.activeInline != nil && m.focus == uiFocusEditor {
		if done, cmd := m.activeInline.HandleKey(msg); done {
			prev := m.activeInline
			m.activeInline = nil
			m.textarea.Focus()
			m.updateLayoutAndSize()
			if cmd != nil {
				cmds = append(cmds, cmd)
			} else if cod, ok := prev.(dialog.CmdOnDone); ok {
				if c := cod.PendingCmd(); c != nil {
					cmds = append(cmds, c)
				}
			}
		} else {
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			if m.activeInline.HeightChanged() {
				m.updateLayoutAndSize()
			}
		}
		return tea.Batch(cmds...)
	}

	// Handle cancel key when agent is busy.
	if key.Matches(msg, m.keyMap.Chat.Cancel) {
		if m.isAgentBusy() {
			if cmd := m.cancelAgent(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return tea.Batch(cmds...)
		}
	}

	// Keyboard controls for the expanded native queue panel.
	if cmd, handled := m.handleQueuePanelKey(msg); handled {
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
		return tea.Batch(cmds...)
	}

	switch m.state {
	case uiInitialize:
		cmds = append(cmds, m.updateInitializeView(msg)...)
		return tea.Batch(cmds...)
	case uiChat, uiLanding:
		switch m.focus {
		case uiFocusEditor:
			// Handle completions if open.
			if m.completionsOpen {
				if msg, ok := m.completions.Update(msg); ok {
					switch msg := msg.(type) {
					case completions.SelectionMsg[completions.FileCompletionValue]:
						cmds = append(cmds, m.insertFileCompletion(msg.Value.Path))
						m.closeCompletions()
					case completions.ClosedMsg:
						m.completionsOpen = false
					}
					return tea.Batch(cmds...)
				}
			}

			switch {
			case key.Matches(msg, m.keyMap.ShiftTab):
				if cmd := m.toggleInputMode(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Editor.AddImage):
				if !m.currentModelSupportsImages() {
					break
				}
				if cmd := m.openFilesDialog(); cmd != nil {
					cmds = append(cmds, cmd)
				}

			case key.Matches(msg, m.keyMap.Editor.PasteImage):
				if !m.currentModelSupportsImages() {
					break
				}
				cmds = append(cmds, m.pasteImageFromClipboard)
			case key.Matches(msg, m.keyMap.Editor.PasteText):
				cmds = append(cmds, m.pasteTextFromClipboard)

			case key.Matches(msg, m.keyMap.Editor.SendMessage):
				if m.modeSwitching {
					cmds = append(cmds, util.ReportInfo("Switching input mode, one moment..."))
					break
				}
				prevHeight := m.textarea.Height()
				value := m.textarea.Value()
				if before, ok := strings.CutSuffix(value, "\\"); ok {
					// If the last character is a backslash, remove it and add a newline.
					m.textarea.SetValue(before)
					if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
						cmds = append(cmds, cmd)
					}
					break
				}

				value = strings.TrimSpace(value)
				if value == "exit" || value == "quit" {
					if cmd := m.resetComposerDraft(prevHeight, false); cmd != nil {
						cmds = append(cmds, cmd)
					}
					return m.openQuitDialog()
				}

				if m.bangMode && value != "" {
					var bangCmds []tea.Cmd
					if cmd := m.resetComposerDraft(prevHeight, false); cmd != nil {
						bangCmds = append(bangCmds, cmd)
					}
					m.bangMode = false
					m.setEditorPrompt(m.permModeCached())
					m.randomizePlaceholders()
					m.historyReset()
					bangCmds = append(bangCmds, m.runShellCommand(value))
					return tea.Batch(bangCmds...)
				}

				// Native /recap and /btw typed aliases are intercepted before
				// sideband/agent commands so native features always win and
				// the slash line is never sent as a prompt.
				if cmd, ok := m.handleNativeSlashAlias(value); ok {
					if reset := m.resetComposerDraft(prevHeight, false); reset != nil {
						cmds = append(cmds, reset)
					}
					m.randomizePlaceholders()
					m.historyReset()
					if cmd != nil {
						cmds = append(cmds, cmd)
					}
					return tea.Batch(cmds...)
				}

				// A typed /agent is a local report, not a prompt. It is
				// intercepted before the send path so the agent never sees
				// it; other slash commands keep their normal route.
				if cmd, ok := m.handleAgentCommand(value); ok {
					if reset := m.resetComposerDraft(prevHeight, false); reset != nil {
						cmds = append(cmds, reset)
					}
					m.randomizePlaceholders()
					m.historyReset()
					if cmd != nil {
						cmds = append(cmds, cmd)
					}
					return tea.Batch(cmds...)
				}

				// A slash line matching a sideband-advertised command runs
				// through commands.execute instead of session/prompt. Unknown
				// slash text falls through to the normal prompt path.
				if cmd, ok := m.handleSidebandCommand(value); ok {
					if reset := m.resetComposerDraft(prevHeight, true); reset != nil {
						cmds = append(cmds, reset)
					}
					m.randomizePlaceholders()
					m.historyReset()
					if cmd != nil {
						cmds = append(cmds, cmd)
					}
					return tea.Batch(cmds...)
				}

				attachments := m.orderedComposerAttachments(value)
				if len(value) == 0 && !message.ContainsTextAttachment(attachments) {
					if cmd := m.resetComposerDraft(prevHeight, true); cmd != nil {
						cmds = append(cmds, cmd)
					}
					// Retry a failed lifecycle operation on an empty submit.
					if m.sessionCreateErr != nil {
						return tea.Batch(append(cmds, m.retrySessionCreation())...)
					}
					if m.sessionLoadErr != nil {
						return tea.Batch(append(cmds, m.retrySessionLoad())...)
					}
					if m.turnRetry != nil && m.hasSession() {
						return tea.Batch(append(cmds, m.retryFailedTurn())...)
					}
					// Enter on an empty editor while a ready plan is pending
					// reopens the dismissed handoff prompt.
					if m.mode == uiInputModePlan && m.hasSession() && m.planReadySessionID == m.session.ID {
						m.openPlanHandoff()
					}
					return tea.Batch(cmds...)
				}

				m.randomizePlaceholders()
				m.historyReset()

				// The draft is cleared by submitComposerMessage once the
				// prompt is accepted; a session/auth failure keeps it.
				return tea.Batch(append(cmds, m.submitComposerMessage(value, attachments, prevHeight))...)
			case key.Matches(msg, m.keyMap.Chat.NewSession):
				if !m.hasSession() {
					break
				}
				if m.isAgentBusy() {
					cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before starting a new session..."))
					break
				}
				if cmd := m.newSession(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Tab):
				if m.state != uiLanding {
					m.setState(m.state, uiFocusMain)
					m.textarea.Blur()
					m.chat.Focus()
					m.chat.SetSelected(m.chat.Len() - 1)
				}
			case key.Matches(msg, m.keyMap.Editor.OpenEditor):
				if m.isAgentBusy() {
					cmds = append(cmds, util.ReportWarn("Agent is working, please wait..."))
					break
				}
				editorValue := m.textarea.Value()
				if m.bangMode {
					editorValue = "!" + editorValue
				}
				cmds = append(cmds, m.openEditor(editorValue))
			case key.Matches(msg, m.keyMap.Editor.Newline):
				prevHeight := m.textarea.Height()
				m.textarea.InsertRune('\n')
				m.closeCompletions()
				cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))
			case key.Matches(msg, m.keyMap.Editor.CopySelection):
				if m.textarea.HasSelection() {
					cmds = append(cmds, common.CopyToClipboardWithCallback(
						m.textarea.SelectedText(),
						"Selection copied to clipboard",
						nil,
					))
					m.textarea.ClearSelection()
				}
			case key.Matches(msg, m.keyMap.Editor.CutSelection):
				if m.textarea.HasSelection() {
					if cut, changed, cmd := m.cutComposerSelection(); changed {
						cmds = append(cmds, common.CopyToClipboardWithCallback(
							cut,
							"Selection cut to clipboard",
							nil,
						))
						if cmd != nil {
							cmds = append(cmds, cmd)
						}
					} else {
						cmds = append(cmds, common.CopyToClipboardWithCallback(
							m.textarea.SelectedText(),
							"Selection cut to clipboard",
							nil,
						))
						m.textarea.DeleteSelection()
						m.reconcileComposerTokensAfterTextEdit()
					}
				}
			case key.Matches(msg, m.keyMap.Editor.HistoryPrev):
				cmd := m.handleHistoryUp(msg)
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Editor.HistoryNext):
				cmd := m.handleHistoryDown(msg)
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Editor.Escape):
				cmd := m.handleHistoryEscape(msg)
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Editor.Commands) && m.textarea.Value() == "":
				if cmd := m.openCommandsDialog(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			default:
				if handleGlobalKeys(msg) {
					// Handle global keys first before passing to textarea.
					break
				}

				// Bang mode: backspace on already-empty prompt exits.
				if m.bangMode && m.bangWasEmpty && msg.Code == tea.KeyBackspace {
					m.bangMode = false
					m.bangWasEmpty = false
					m.setEditorPrompt(m.permModeCached())
					break
				}

				// Check for @ trigger before passing to textarea.
				curValue := m.textarea.Value()
				curIdx := len(curValue)

				// Trigger completions on @.
				if msg.String() == "@" && !m.completionsOpen {
					// Only show if beginning of prompt or after whitespace.
					if curIdx == 0 || (curIdx > 0 && isWhitespace(curValue[curIdx-1])) {
						m.completionsOpen = true
						m.completionsQuery = ""
						m.completionsStartIndex = curIdx
						m.completionsPositionStart = m.completionsPosition()
						depth, limit := m.com.Config().Options.TUI.Completions.Limits()
						cmds = append(cmds, m.completions.Open(depth, limit, nil))
					}
				}

				// remove the details if they are open when user starts typing
				if m.detailsOpen {
					m.detailsOpen = false
					m.updateLayoutAndSize()
				}

				if handled, cmd := m.handleComposerTokenEditKey(msg); handled {
					if cmd != nil {
						cmds = append(cmds, cmd)
					}
					m.updateHistoryDraft(curValue)
					return tea.Batch(cmds...)
				}

				prevHeight := m.textarea.Height()
				prevLine, prevCol := m.textarea.Line(), m.textarea.Column()
				cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))
				m.snapComposerCursorOutsideTokens(prevLine, prevCol)
				if m.textarea.Value() != curValue {
					m.reconcileComposerTokensAfterTextEdit()
				}

				// Bang mode: enter when "!" is typed at the start of the
				// prompt, optionally preceded by whitespace (either on an
				// empty/whitespace-only prompt or prepended to existing text).
				// Exit on backspace clearing the last character.
				newVal := m.textarea.Value()
				trimmedNew := strings.TrimLeftFunc(newVal, unicode.IsSpace)
				trimmedCur := strings.TrimLeftFunc(curValue, unicode.IsSpace)
				if !m.bangMode && strings.HasPrefix(trimmedNew, "!") && !strings.HasPrefix(trimmedCur, "!") {
					m.bangMode = true
					m.bangWasEmpty = len(strings.TrimSpace(curValue)) == 0
					// Strip leading whitespace and the "!" from the textarea
					// while preserving the cursor position relative to the
					// command text.
					col := m.textarea.Column()
					line := m.textarea.Line()
					stripped := trimmedNew[1:]
					m.textarea.SetValue(stripped)
					m.textarea.SetCursorColumn(max(0, col-(len(newVal)-len(stripped))))
					_ = line // cursor line doesn't change; prefix removed
					m.setEditorPrompt(m.permModeCached())
				} else if m.bangMode && newVal == "" && curValue != "" {
					// Just cleared last character; mark empty, stay in bang mode.
					m.bangWasEmpty = true
				} else if m.bangMode && newVal != "" {
					m.bangWasEmpty = false
				}

				// Any text modification becomes the current draft.
				m.updateHistoryDraft(curValue)

				// After updating textarea, check if we need to filter completions.
				// Skip filtering on the initial @ keystroke since items are loading async.
				if m.completionsOpen && msg.String() != "@" {
					newValue := m.textarea.Value()
					newIdx := len(newValue)

					// Close completions if cursor moved before start.
					if newIdx <= m.completionsStartIndex {
						m.closeCompletions()
					} else if msg.String() == "space" {
						// Close on space.
						m.closeCompletions()
					} else {
						// Extract current word and filter.
						word := m.textareaWord()
						if strings.HasPrefix(word, "@") {
							m.completionsQuery = word[1:]
							m.completions.Filter(m.completionsQuery)
						} else if m.completionsOpen {
							m.closeCompletions()
						}
					}
				}
			}
		case uiFocusMain:
			switch {
			case key.Matches(msg, m.keyMap.Chat.ClearHighlight):
				m.chat.ClearMessageFocus()
			case key.Matches(msg, m.keyMap.Chat.FocusMessage):
				delta := 1
				if msg.String() == "ctrl+p" {
					delta = -1
				}
				if m.chat.FocusMessage(delta) {
					m.markScrollOnly()
				}
			case key.Matches(msg, m.keyMap.Chat.Activate):
				m.chat.ToggleFocusedToolExpanded()
			case key.Matches(msg, m.keyMap.Chat.Actions):
				m.openMessageActionsForFocused()
			case key.Matches(msg, m.keyMap.ShiftTab):
				if cmd := m.toggleInputMode(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Tab):
				if m.btwDockVisible() {
					m.focusBtwDock()
					break
				}
				m.focus = uiFocusEditor
				m.sidebarScrollbarVisible = false
				cmds = append(cmds, m.textarea.Focus())
				m.chat.Blur()
			case key.Matches(msg, m.keyMap.Chat.FocusSidebar):
				if m.state == uiChat && !m.isCompact && m.hasSession() && !m.btwDockVisible() && m.sidebarScrollable {
					m.focus = uiFocusSidebar
					m.chat.Blur()
				}
			case key.Matches(msg, m.keyMap.Chat.NewSession):
				if !m.hasSession() {
					break
				}
				if m.isAgentBusy() {
					cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before starting a new session..."))
					break
				}
				m.focus = uiFocusEditor
				if cmd := m.newSession(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Chat.Expand):
				m.chat.ToggleExpandedSelectedItem()
			case key.Matches(msg, m.keyMap.Chat.Up):
				m.markScrollOnly()
				m.chat.ScrollBy(-1)
				if !m.chat.SelectedItemInView() {
					m.chat.SelectPrev()
					m.chat.ScrollToSelected()
				}
			case key.Matches(msg, m.keyMap.Chat.Down):
				m.markScrollOnly()
				m.chat.ScrollBy(1)
				if !m.chat.SelectedItemInView() {
					m.chat.SelectNext()
					m.chat.ScrollToSelected()
				}
			case key.Matches(msg, m.keyMap.Chat.UpOneItem):
				m.chat.SelectPrev()
				m.chat.ScrollToSelected()
			case key.Matches(msg, m.keyMap.Chat.DownOneItem):
				m.chat.SelectNext()
				m.chat.ScrollToSelected()
			case key.Matches(msg, m.keyMap.Chat.HalfPageUp):
				m.markScrollOnly()
				m.chat.ScrollBy(-m.chat.Height() / 2)
				m.chat.SelectFirstInView()
			case key.Matches(msg, m.keyMap.Chat.HalfPageDown):
				m.markScrollOnly()
				m.chat.ScrollBy(m.chat.Height() / 2)
				m.chat.SelectLastInView()
			case key.Matches(msg, m.keyMap.Chat.PageUp):
				m.markScrollOnly()
				m.chat.ScrollBy(-m.chat.Height())
				m.chat.SelectFirstInView()
			case key.Matches(msg, m.keyMap.Chat.PageDown):
				m.markScrollOnly()
				m.chat.ScrollBy(m.chat.Height())
				m.chat.SelectLastInView()
			case key.Matches(msg, m.keyMap.Chat.Home):
				m.chat.ScrollToTop()
				m.chat.SelectFirst()
			case key.Matches(msg, m.keyMap.Chat.End):
				m.chat.ScrollToBottomAndSelectLast()
			default:
				if ok, cmd := m.chat.HandleKeyMsg(msg); ok {
					cmds = append(cmds, cmd)
				} else {
					handleGlobalKeys(msg)
				}
			}
		case uiFocusSidebar:
			if m.state != uiChat || m.isCompact || !m.hasSession() {
				break
			}
			switch {
			case key.Matches(msg, m.keyMap.Chat.Up):
				m.sidebarOffset = max(0, m.sidebarOffset-4)
				m.sidebarScrollbarSeq++
			case key.Matches(msg, m.keyMap.Chat.Down):
				maxOffset := m.sidebarMaxOffsetVal
				if m.sidebarOffset < maxOffset {
					m.sidebarOffset = min(m.sidebarOffset+4, maxOffset)
					m.sidebarScrollbarSeq++
				}
			case key.Matches(msg, m.keyMap.Chat.Home):
				m.sidebarOffset = 0
				m.sidebarScrollbarSeq++
			case key.Matches(msg, m.keyMap.Chat.End):
				m.sidebarOffset = m.sidebarMaxOffsetVal
				m.sidebarScrollbarSeq++
			case key.Matches(msg, m.keyMap.Chat.Activate):
				if index := m.defaultKeyboardJobIndex(); index >= 0 {
					if cmd := m.clickSidebarJob(index); cmd != nil {
						cmds = append(cmds, cmd)
					}
				} else if cmd := m.clickSidebarGoal(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Chat.FocusChat):
				m.focus = uiFocusMain
				m.sidebarScrollbarVisible = false
				m.chat.Focus()
			case key.Matches(msg, m.keyMap.Tab):
				m.focus = uiFocusEditor
				m.sidebarScrollbarVisible = false
				cmds = append(cmds, m.textarea.Focus())
				m.chat.Blur()
			default:
				handleGlobalKeys(msg)
			}
		default:
			handleGlobalKeys(msg)
		}
	default:
		handleGlobalKeys(msg)
	}

	return tea.Sequence(cmds...)
}

// drawHeader draws the header section of the UI.
func (m *UI) drawHeader(scr uv.Screen, area uv.Rectangle) {
	m.header.drawHeader(
		scr,
		area,
		m.session,
		m.isCompact,
		m.detailsOpen,
		m.headerHintHovered,
		area.Dx(),
		m.gitBranchLabel(),
	)
}

// Draw implements [uv.Drawable] and draws the UI model.
func (m *UI) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	m.syncClock()
	m.frameNow = m.animClock.clock()
	m.frameNowSet = true
	defer func() {
		m.chromeTimerSig = m.chromeTimerSignature(m.frameNow)
		m.frameNowSet = false
	}()
	layout := m.generateLayout(area.Dx(), area.Dy())
	m.btwDockCursor = nil

	if m.layout != layout {
		m.layout = layout
		m.updateSize()
	} else if m.state == uiChat && m.hasSession() {
		// Re-render pills on every draw so the box appears even when
		// the layout footprint hasn't changed (e.g. todos arrived
		// while the panel was collapsed). updateSize already calls
		// renderPills, but only when the layout actually differs;
		// this catches the steady-state case.
		m.renderPills()
	}

	if m.state == uiChat && m.hasSession() && !m.isCompact && !m.btwDockVisible() {
		m.updateSidebarScrollState()
	}

	// The pills targets are recorded where renderPills paints them; drop
	// them when this frame has no pill row.
	if !(m.state == uiChat && layout.pills.Dy() > 0 && m.pillsView != "") {
		m.clearPillGeometry()
		m.pillsHovered = false
		m.pillsHoverPill = 0
	}
	if !(m.state == uiChat && m.isCompact && m.detailsOpen) {
		m.detailsPanelArea = image.Rectangle{}
		m.detailsFileRects = m.detailsFileRects[:0]
		m.detailsHoverFile = 0
	}

	// Clear the screen first
	screen.Clear(scr)

	switch m.state {
	case uiInitialize:
		m.drawHeader(scr, layout.header)

		main := uv.NewStyledString(m.initializeView())
		main.Draw(scr, layout.main)

	case uiLanding:
		m.drawHeader(scr, layout.header)
		main := uv.NewStyledString(m.landingView())
		main.Draw(scr, layout.main)
		m.drawLifecycleNotice(scr, layout.main)

		if m.activeInline != nil {
			m.activeInline.SetFocused(m.focus == uiFocusEditor)
			if collapsed, ok := m.collapsedInlineEditor(); ok {
				collapsed.DrawCollapsed(scr, layout.editor)
				m.inlineCursor = nil
			} else {
				m.inlineCursor = m.activeInline.Draw(scr, layout.editor)
			}
		} else {
			editor := uv.NewStyledString(m.renderEditorView(m.editorContentWidth()))
			editor.Draw(scr, layout.editor)
			m.inlineCursor = nil
		}

	case uiChat:
		if m.btwSceneVisible() {
			// The full-screen BTW scene replaces the workspace (chat,
			// sidebar and composer) instead of stacking another modal on it.
			m.drawBtwPanel(scr, layout.scene, true)
			break
		}

		if m.isCompact {
			m.drawHeader(scr, layout.header)
		} else if !m.btwDockVisible() {
			m.drawSidebar(scr, layout.sidebar)
		}

		m.chat.Draw(scr, layout.main)
		m.drawAutoRecap(scr, layout.recap)
		m.drawLifecycleNotice(scr, layout.main)
		m.drawStalledNotice(scr, layout.main)
		m.drawBackToBottom(scr, layout.main)
		m.drawHoverTooltip(scr, layout.main)
		if layout.pills.Dy() > 0 && m.pillsView != "" {
			uv.NewStyledString(m.pillsView).Draw(scr, layout.pills)
		}

		if m.activeInline != nil {
			m.activeInline.SetFocused(m.focus == uiFocusEditor)
			if collapsed, ok := m.collapsedInlineEditor(); ok {
				collapsed.DrawCollapsed(scr, layout.editor)
				m.inlineCursor = nil
			} else {
				m.inlineCursor = m.activeInline.Draw(scr, layout.editor)
			}
		} else {
			editor := uv.NewStyledString(m.renderEditorView(m.editorContentWidth()))
			editor.Draw(scr, layout.editor)
			m.inlineCursor = nil
		}

		if m.btwDockVisible() {
			m.drawBtwPanel(scr, layout.sidebar, false)
		}

		// Draw details overlay in compact mode when open
		if m.isCompact && m.detailsOpen {
			m.drawSessionDetails(scr, layout.sessionDetails)
		}
	}

	// Add status and help layer
	m.status.SetMode(m.mode, m.permModeCached())
	m.status.Draw(scr, layout.status)

	// Draw completions popup if open
	m.completionsArea = image.Rectangle{}
	if m.completionsOpen && m.completions.HasItems() {
		w, h := m.completions.Size()
		x := m.completionsPositionStart.X
		y := m.completionsPositionStart.Y - h

		screenW := area.Dx()
		if x+w > screenW {
			x = screenW - w
		}
		x = max(0, x)
		// Offset for the attachments row and the bang risk strip.
		y = max(0, y+1+m.bangWarningHeight())

		m.completionsArea = image.Rect(x, y, x+w, y+h)
		completionsView := uv.NewStyledString(m.completions.Render())
		completionsView.Draw(scr, m.completionsArea)
	}

	// Debugging rendering (visually see when the tui rerenders)
	if os.Getenv("CRUSH_UI_DEBUG") == "true" {
		debugView := lipgloss.NewStyle().Background(lipgloss.ANSIColor(rand.Intn(256))).Width(4).Height(2)
		debug := uv.NewStyledString(debugView.String())
		debug.Draw(scr, image.Rectangle{
			Min: image.Pt(4, 1),
			Max: image.Pt(8, 3),
		})
	}

	// Publish this frame's pointer targets. The dialog region is pushed
	// last, so its full-screen opaque rectangle is on top of every
	// migrated surface below it.
	m.registerMouseRegions(scr.Bounds())

	// This needs to come last to overlay on top of everything. We always pass
	// the full screen bounds because the dialogs will position themselves
	// accordingly.
	if m.dialog.HasDialogs() {
		return m.dialog.Draw(scr, scr.Bounds())
	}

	if m.focus == uiFocusDock && m.btwDockVisible() {
		return m.btwDockCursor
	}

	switch m.focus {
	case uiFocusEditor:
		if m.layout.editor.Dy() <= 0 {
			// Don't show cursor if editor is not visible
			return nil
		}
		if m.detailsOpen && m.isCompact {
			// Don't show cursor if details overlay is open
			return nil
		}

		if m.activeInline != nil {
			if cur := m.inlineCursor; cur != nil {
				cur.X++                        // Adjust for app margins
				cur.Y += m.layout.editor.Min.Y // Inline editor draws from area top
				return cur
			}
			return nil
		}

		if m.textarea.Focused() {
			cur := m.textarea.Cursor()
			cur.X++ // Adjust for app margins
			// Offset for the image strip, separator row, and bang risk strip.
			cur.Y += m.layout.editor.Min.Y + m.editorAttachmentsHeight() + m.bangWarningHeight()
			return cur
		}
	}
	return nil
}

// mouseMode determines the Bubble Tea mouse reporting mode to request for
// the current frame. When mouse support is disabled via configuration, no
// mouse mode is requested so the terminal emulator (or tmux) can handle
// text selection, copy/paste, and scrolling natively. Inline editors,
// hoverable dialogs, and chat hover need motion events even without a
// button pressed (e.g. for hover/drag), so they use MouseModeAllMotion;
// everything else only needs click/drag tracking via MouseModeCellMotion.
//
// AllMotion is what makes hover possible, but it also means the terminal
// forwards drags instead of selecting text: native selection then needs
// Shift (or the mouse support toggle).
func mouseMode(enabled, wantsMotion, wantsHover bool) tea.MouseMode {
	switch {
	case !enabled:
		return tea.MouseModeNone
	case wantsMotion || wantsHover:
		return tea.MouseModeAllMotion
	default:
		return tea.MouseModeCellMotion
	}
}

// hoverThrottle bounds how often pointer motion updates chat hover. Roughly
// 33 updates per second keeps the highlight and tooltip responsive while
// sparing a fast pointer (and a remote SSH/tmux link) a message and redraw
// per cell.
const hoverThrottle = 30 * time.Millisecond

// wantsChatHover reports whether the current frame should request motion
// events for chat hover.
func (m *UI) wantsChatHover() bool {
	return m.mouseHover && m.state == uiChat && m.chat != nil && m.chat.HasContent() && !m.dialog.HasDialogs()
}

// router returns the pointer router, creating it lazily for models built
// directly in tests that bypass New.
func (m *UI) router() *mouse.Router {
	if m.mouseRouter == nil {
		m.mouseRouter = mouse.NewRouter()
	}
	return m.mouseRouter
}

// viewMouseMode is the mouse reporting mode for the frame that was just
// painted. It must run after Draw (or on a cache hit, after the previous
// frame's regions were kept) so the mode reflects the regions on screen and
// the terminal starts reporting hover in the same frame the popup appears.
func (m *UI) viewMouseMode() tea.MouseMode {
	wantsHover := m.wantsChatHover()
	if m.mouseHover {
		wantsHover = wantsHover || m.router().WantsHover() ||
			(m.completionsOpen && m.completions != nil && m.completions.HasItems())
	}
	return mouseMode(m.mouseEnabled, m.activeInline != nil || m.dialog.HandlesHover(), wantsHover)
}

// registerMouseRegions publishes the pointer targets of this frame in paint
// order. Only the surfaces migrated to the router are registered; widgets
// that still own their mouse handling (chat text selection, image regions,
// question compositors) keep using the legacy paths. The composer textarea
// and its compact image strip are migrated, so their press capture cannot
// leak into the chat.
func (m *UI) registerMouseRegions(screen image.Rectangle) {
	r := m.router()
	r.BeginFrame()

	if m.state == uiChat && !m.isCompact && m.hasSession() && !m.btwDockVisible() {
		m.registerSidebarMouseRegions(r)
	}
	m.registerChatScrollbarRegion(r)
	m.registerComposerMouseRegions(r)

	if m.state == uiChat && m.chat != nil && m.backToBottomVisible() {
		r.Push(mouse.Region{
			ID:   "back-to-bottom",
			Rect: m.backToBottomArea,
			Hover: func(e mouse.HoverEvent) bool {
				return m.setBackToBottomHover(!e.Leave)
			},
			Press: func(mouse.Event) tea.Cmd {
				m.clearChatHover()
				m.chat.ClearMessageFocus()
				m.chat.ScrollToBottom()
				m.chat.SelectLast()
				m.backToBottomHovered = false
				m.invalidateFrames()
				return nil
			},
		})
	}

	if !m.recapRowArea.Empty() {
		r.Push(mouse.Region{
			ID:   "auto-recap",
			Rect: m.recapRowArea,
			Hover: func(e mouse.HoverEvent) bool {
				return m.setAutoRecapHover(!e.Leave)
			},
			Press: func(e mouse.Event) tea.Cmd {
				if image.Pt(e.Mouse.X, e.Mouse.Y).In(m.recapDismissArea) {
					return m.dismissAutoRecapFromMouse()
				}
				return m.openRecapPanelWithResult(m.autoRecap.result)
			},
		})
	}

	if !m.pillsRowArea.Empty() {
		r.Push(mouse.Region{
			ID:   "pills",
			Rect: m.pillsRowArea,
			Hover: func(e mouse.HoverEvent) bool {
				return m.setPillsHoverAt(e.Mouse.X, e.Mouse.Y, e.Leave)
			},
			Press: func(e mouse.Event) tea.Cmd {
				return m.clickPillsAt(e.Mouse.X, e.Mouse.Y)
			},
		})
	}
	if !m.pillsListArea.Empty() {
		r.Push(mouse.Region{
			ID:   "queue-list",
			Rect: m.pillsListArea,
			Hover: func(e mouse.HoverEvent) bool {
				return m.setQueueListHoverAt(e.Mouse.X, e.Mouse.Y, e.Leave)
			},
			Press: func(e mouse.Event) tea.Cmd {
				return m.clickQueueListAt(e.Mouse.X, e.Mouse.Y)
			},
		})
	}

	if m.state == uiChat && m.isCompact && m.header != nil && !m.header.detailsHintArea.Empty() {
		r.Push(mouse.Region{
			ID:   "header-hint",
			Rect: m.header.detailsHintArea,
			Hover: func(e mouse.HoverEvent) bool {
				return m.setHeaderHintHover(!e.Leave)
			},
			Press: func(mouse.Event) tea.Cmd {
				m.headerHintHovered = false
				return m.toggleSessionDetails()
			},
		})
	}

	if helpRect := m.statusHelpRegion(); !helpRect.Empty() {
		r.Push(mouse.Region{
			ID:   "status-help",
			Rect: helpRect,
			Hover: func(e mouse.HoverEvent) bool {
				changed := false
				if e.Leave {
					changed = m.status.SetHelpHoverAt(-1, -1)
				} else {
					changed = m.status.SetHelpHoverAt(e.Mouse.X, e.Mouse.Y)
				}
				if changed {
					m.invalidateFrames()
				}
				return changed
			},
			Press: func(e mouse.Event) tea.Cmd {
				return m.clickStatusHelp(e.Mouse.X, e.Mouse.Y)
			},
		})
	}
	if m.status != nil {
		if noticeRect := m.status.NoticeArea(); !noticeRect.Empty() && m.status.CanExpand() {
			r.Push(mouse.Region{
				ID:   "status-notice",
				Rect: noticeRect,
				Press: func(mouse.Event) tea.Cmd {
					return m.clickStatusNotice()
				},
			})
		}
	}
	if !m.stalledStopArea.Empty() {
		r.Push(mouse.Region{
			ID:   "turn-stalled-stop",
			Rect: m.stalledStopArea,
			Press: func(mouse.Event) tea.Cmd {
				return m.stopStalledTurn()
			},
		})
	}

	if m.state == uiChat && m.isCompact && m.detailsOpen {
		// The open overlay is opaque over the whole screen so a click
		// outside its panel closes it instead of reaching the chat or the
		// editor underneath. Inside, only the modified-file rows act.
		r.Push(mouse.Region{
			ID:      "session-details",
			Rect:    screen,
			Buttons: mouse.ButtonLeft | mouse.ButtonMiddle | mouse.ButtonRight,
			Opaque:  true,
			Hover: func(e mouse.HoverEvent) bool {
				if e.Leave {
					return m.setDetailsFileHover(-1, true)
				}
				return m.setDetailsFileHover(m.detailsFileAt(e.Mouse.X, e.Mouse.Y), false)
			},
			Press: func(e mouse.Event) tea.Cmd {
				p := image.Pt(e.Mouse.X, e.Mouse.Y)
				if !p.In(m.detailsPanelArea) {
					m.closeSessionDetails()
					return nil
				}
				if e.Mouse.Button != tea.MouseLeft {
					return nil
				}
				if index := m.detailsFileAt(p.X, p.Y); index >= 0 {
					return m.openSessionFile(index)
				}
				return nil
			},
			Wheel: func(mouse.Event) tea.Cmd {
				// The details panel has no scroll offset; claim the wheel
				// so it cannot scroll the transcript behind the overlay.
				return nil
			},
		})
	}

	if m.completionsOpen && m.completions != nil && m.completions.HasItems() && !m.completionsArea.Empty() {
		r.Push(mouse.Region{
			ID:     "completions",
			Rect:   m.completionsArea,
			Opaque: true,
			Hover: func(e mouse.HoverEvent) bool {
				if e.Leave {
					return m.completions.ClearHover()
				}
				return m.completions.HoverAt(e.Point.X, e.Point.Y)
			},
			Press: func(e mouse.Event) tea.Cmd {
				if m.completions.HandleScrollbarPress(e.Point.X, e.Point.Y) {
					m.invalidateFrames()
					return nil
				}
				if m.completions.SelectAt(e.Point.X, e.Point.Y) {
					m.invalidateFrames()
				}
				return nil
			},
			Drag: func(e mouse.Event) {
				if m.completions.HandleScrollbarDrag(e.Point.Y) {
					m.invalidateFrames()
				}
			},
			Release: func(mouse.Event) tea.Cmd {
				m.completions.HandleScrollbarRelease()
				return nil
			},
			Wheel: func(e mouse.Event) tea.Cmd {
				m.completions.ScrollBy(common.WheelLines(e.DeltaY))
				m.invalidateFrames()
				return nil
			},
		})
	}

	m.registerBtwMouseRegion(r)

	if m.dialog.HasDialogs() {
		// The front dialog is opaque over the whole screen: any click,
		// wheel or hover that reaches it is consumed here, so nothing
		// underneath the overlay can react to it.
		r.Push(mouse.Region{
			ID:      "dialog",
			Rect:    screen,
			Buttons: mouse.ButtonLeft | mouse.ButtonMiddle | mouse.ButtonRight,
			Opaque:  true,
			Hover: func(e mouse.HoverEvent) bool {
				m.clearChatHover()
				m.dialog.Update(tea.MouseMotionMsg(e.Mouse))
				return false
			},
			Press: func(e mouse.Event) tea.Cmd {
				return m.handleDialogMsg(tea.MouseClickMsg(e.Mouse))
			},
			Drag: func(e mouse.Event) {
				m.clearChatHover()
				m.dialog.Update(tea.MouseMotionMsg(e.Mouse))
			},
			Release: func(e mouse.Event) tea.Cmd {
				m.dialog.Update(tea.MouseReleaseMsg(e.Mouse))
				return nil
			},
			Wheel: func(e mouse.Event) tea.Cmd {
				return m.handleDialogMsg(common.CoalescedWheelMsg{
					Mouse:  e.Mouse,
					DeltaX: e.DeltaX,
					DeltaY: e.DeltaY,
				})
			},
		})
	}
}

// registerBtwMouseRegion publishes only the dock rectangle (or the
// full-screen scene rectangle). The dock region is deliberately non-opaque:
// it must not swallow clicks, wheel events or hover outside its own cells,
// and the chat/composer/status targets keep working beside it.
func (m *UI) registerBtwMouseRegion(r *mouse.Router) {
	d := m.btwPanel
	if d == nil {
		return
	}
	if m.btwSceneVisible() {
		area := m.layout.scene
		if area.Empty() {
			return
		}
		r.Push(mouse.Region{
			ID:      "btw-scene",
			Rect:    area,
			Buttons: mouse.ButtonLeft | mouse.ButtonMiddle | mouse.ButtonRight,
			Opaque:  true,
			Hover: func(e mouse.HoverEvent) bool {
				if e.Leave {
					changed := d.HandleDockMotion(-1, -1)
					if changed {
						m.invalidateFrames()
					}
					return changed
				}
				changed := d.HandleDockMotion(e.Mouse.X, e.Mouse.Y)
				if changed {
					m.invalidateFrames()
				}
				return changed
			},
			Press: func(e mouse.Event) tea.Cmd {
				if e.Mouse.Button != tea.MouseLeft {
					return nil
				}
				m.focusBtwDock()
				return m.handleSideQuestionAction(d.HandleDockClick(tea.MouseClickMsg(e.Mouse)))
			},
			Wheel: func(e mouse.Event) tea.Cmd {
				return m.handleSideQuestionAction(d.HandleDockWheel(e.DeltaY))
			},
		})
		return
	}
	if !m.btwDockVisible() {
		return
	}
	r.Push(mouse.Region{
		ID:   "btw-dock",
		Rect: m.layout.sidebar,
		Hover: func(e mouse.HoverEvent) bool {
			if e.Leave {
				changed := d.HandleDockMotion(-1, -1)
				if changed {
					m.invalidateFrames()
				}
				return changed
			}
			changed := d.HandleDockMotion(e.Mouse.X, e.Mouse.Y)
			if changed {
				m.invalidateFrames()
			}
			return changed
		},
		Press: func(e mouse.Event) tea.Cmd {
			if e.Mouse.Button != tea.MouseLeft {
				return nil
			}
			m.focusBtwDock()
			return m.handleSideQuestionAction(d.HandleDockClick(tea.MouseClickMsg(e.Mouse)))
		},
		Wheel: func(e mouse.Event) tea.Cmd {
			return m.handleSideQuestionAction(d.HandleDockWheel(e.DeltaY))
		},
	})
}

// registerSidebarMouseRegions publishes the visible subagent and modified-file
// rows so hover and clicks land on the row under the pointer without
// re-deriving the virtual scroll geometry in the event handlers.
func (m *UI) registerSidebarMouseRegions(r *mouse.Router) {
	if m.sidebarContentRect.Empty() {
		return
	}
	// Child rows sit above the file rows in the sidebar. They are pushed
	// first so a modified-file row (and the scrollbar, pushed last) still
	// wins if their rectangles ever overlap.
	for _, area := range m.sidebarGoalAreas {
		if area.rect.Empty() || m.sessionGoal == nil {
			continue
		}
		r.Push(mouse.Region{
			ID:   "sidebar-goal",
			Rect: area.rect,
			Hover: func(e mouse.HoverEvent) bool {
				return m.setSidebarGoalHover(!e.Leave, e.Leave)
			},
			Press: func(mouse.Event) tea.Cmd {
				return m.clickSidebarGoal()
			},
		})
	}
	for _, area := range m.sidebarSubagentAreas {
		if area.index < 0 || area.index >= len(m.sessionSubagents) || area.rect.Empty() {
			continue
		}
		index := area.index
		region := mouse.Region{
			ID:   "sidebar-subagent-" + strconv.Itoa(index),
			Rect: area.rect,
			Press: func(mouse.Event) tea.Cmd {
				return m.clickSidebarSubagent(index)
			},
		}
		if m.subagentOpenBlockReason(m.sessionSubagents[index]) == "" {
			region.Hover = func(e mouse.HoverEvent) bool {
				return m.setSidebarSubagentHover(index, e.Leave)
			}
		}
		r.Push(region)
	}
	for _, area := range m.sidebarJobAreas {
		if area.index < 0 || area.index >= len(m.sessionJobs) || area.rect.Empty() {
			continue
		}
		index := area.index
		r.Push(mouse.Region{
			ID:   "sidebar-job-" + strconv.Itoa(index),
			Rect: area.rect,
			Hover: func(e mouse.HoverEvent) bool {
				return m.setSidebarJobHover(index, e.Leave)
			},
			Press: func(mouse.Event) tea.Cmd {
				return m.clickSidebarJob(index)
			},
		})
	}
	for i, row := range m.sidebarFileRows {
		if i >= len(m.sessionFiles) {
			break
		}
		line := row - m.sidebarOffset
		if line < 0 || line >= m.sidebarContentRect.Dy() {
			continue
		}
		y := m.sidebarContentRect.Min.Y + line
		index := i
		r.Push(mouse.Region{
			ID:   "sidebar-file-" + strconv.Itoa(i),
			Rect: image.Rect(m.sidebarContentRect.Min.X, y, m.sidebarContentRect.Max.X, y+1),
			Hover: func(e mouse.HoverEvent) bool {
				return m.setSidebarFileHover(index, e.Leave)
			},
			Press: func(mouse.Event) tea.Cmd {
				m.clearChatHover()
				if m.chat != nil {
					m.chat.ClearMessageFocus()
				}
				return m.openSessionFile(index)
			},
		})
	}

	// The scrollbar column sits on the right edge of the content rect and
	// is pushed after the file rows so it wins where they overlap.
	if !m.sidebarScrollbarArea.Empty() {
		r.Push(mouse.Region{
			ID:   "sidebar-scrollbar",
			Rect: m.sidebarScrollbarArea,
			Hover: func(e mouse.HoverEvent) bool {
				changed := m.SetSidebarScrollbarHover(!e.Leave)
				if m.chat != nil && m.chat.ClearHover() {
					changed = true
				}
				if m.sidebarHoverFile != 0 {
					m.sidebarHoverFile = 0
					changed = true
				}
				if m.sidebarHoverSubagent != 0 {
					m.sidebarHoverSubagent = 0
					changed = true
				}
				if m.sidebarHoverJob != 0 {
					m.sidebarHoverJob = 0
					changed = true
				}
				if m.sidebarHoverGoal {
					m.sidebarHoverGoal = false
					changed = true
				}
				m.lastHover = time.Time{}
				if changed {
					m.invalidateFrames()
				}
				return changed
			},
			Press: func(e mouse.Event) tea.Cmd {
				m.clearChatHover()
				if m.chat != nil {
					m.chat.ClearMessageFocus()
				}
				m.SidebarScrollbarPress(e.Point.Y)
				m.invalidateFrames()
				return nil
			},
			Drag: func(e mouse.Event) {
				m.SidebarScrollbarDrag(e.Point.Y)
				m.invalidateFrames()
			},
			Release: func(mouse.Event) tea.Cmd {
				m.SidebarScrollbarRelease()
				return nil
			},
		})
	}
}

// registerChatScrollbarRegion publishes the transcript scrollbar painted by
// the last frame. Its rectangle comes from Chat.Draw, so hit testing covers
// exactly the rows that were painted (including the layout.main origin).
func (m *UI) registerChatScrollbarRegion(r *mouse.Router) {
	if m.chat == nil || m.state != uiChat {
		return
	}
	area := m.chat.ScrollbarArea()
	if area.Empty() {
		return
	}
	r.Push(mouse.Region{
		ID:   "chat-scrollbar",
		Rect: area,
		Hover: func(e mouse.HoverEvent) bool {
			changed := m.chat.SetScrollbarHover(!e.Leave)
			if m.chat.ClearHover() {
				changed = true
			}
			if m.sidebarHoverFile != 0 {
				m.sidebarHoverFile = 0
				changed = true
			}
			if m.sidebarHoverSubagent != 0 {
				m.sidebarHoverSubagent = 0
				changed = true
			}
			if m.sidebarHoverJob != 0 {
				m.sidebarHoverJob = 0
				changed = true
			}
			if m.sidebarHoverGoal {
				m.sidebarHoverGoal = false
				changed = true
			}
			if m.backToBottomHovered {
				m.backToBottomHovered = false
				changed = true
			}
			m.lastHover = time.Time{}
			if changed {
				m.invalidateFrames()
			}
			return changed
		},
		Press: func(e mouse.Event) tea.Cmd {
			m.clearChatHover()
			m.chat.ClearMessageFocus()
			m.chat.ScrollbarPress(e.Point.Y)
			m.invalidateFrames()
			return nil
		},
		Drag: func(e mouse.Event) {
			m.chat.ScrollbarDrag(e.Point.Y)
			m.invalidateFrames()
		},
		Release: func(mouse.Event) tea.Cmd {
			m.chat.ScrollbarRelease()
			return nil
		},
	})
}

// setBackToBottomHover updates the jump-to-end highlight, reporting whether
// it changed. The chat hover is cleared when the pill takes over, matching
// the legacy hover path.
func (m *UI) setBackToBottomHover(hovered bool) bool {
	changed := false
	if hovered && m.chat != nil && m.chat.ClearHover() {
		changed = true
	}
	if m.backToBottomHovered != hovered {
		m.backToBottomHovered = hovered
		changed = true
	}
	if changed {
		m.invalidateFrames()
	}
	return changed
}

// setSidebarFileHover updates the highlighted modified-file row (1-based,
// zero for none), reporting whether it changed.
func (m *UI) setSidebarFileHover(index int, leave bool) bool {
	changed := false
	if m.chat != nil && m.chat.ClearHover() {
		changed = true
	}
	m.lastHover = time.Time{}
	hover := index + 1
	if leave {
		hover = 0
	}
	if hover != m.sidebarHoverFile {
		m.sidebarHoverFile = hover
		changed = true
	}
	if m.sidebarHoverSubagent != 0 {
		m.sidebarHoverSubagent = 0
		changed = true
	}
	if m.sidebarHoverJob != 0 {
		m.sidebarHoverJob = 0
		changed = true
	}
	if m.sidebarHoverGoal {
		m.sidebarHoverGoal = false
		changed = true
	}
	if changed {
		m.invalidateFrames()
	}
	return changed
}

// setSidebarSubagentHover updates the highlighted child row (0-based index,
// cleared on leave), reporting whether it changed. Unavailable rows never
// highlight, and taking over the hover clears any file-row highlight.
func (m *UI) setSidebarSubagentHover(index int, leave bool) bool {
	changed := false
	if m.chat != nil && m.chat.ClearHover() {
		changed = true
	}
	m.lastHover = time.Time{}
	hover := index + 1
	if leave {
		hover = 0
	}
	if hover > 0 && (index < 0 || index >= len(m.sessionSubagents) ||
		m.subagentOpenBlockReason(m.sessionSubagents[index]) != "") {
		hover = 0
	}
	if m.sidebarHoverFile != 0 {
		m.sidebarHoverFile = 0
		changed = true
	}
	if m.sidebarHoverJob != 0 {
		m.sidebarHoverJob = 0
		changed = true
	}
	if m.sidebarHoverGoal {
		m.sidebarHoverGoal = false
		changed = true
	}
	if hover != m.sidebarHoverSubagent {
		m.sidebarHoverSubagent = hover
		changed = true
	}
	if changed {
		m.invalidateFrames()
	}
	return changed
}

// statusHelpRegion returns the clickable part of the help hints. A
// notification line is painted over the first status row, so it is carved
// out: those notices must keep any pointer behavior of their own instead of
// being swallowed by the help target.
func (m *UI) statusHelpRegion() image.Rectangle {
	if m.status == nil {
		return image.Rectangle{}
	}
	rect := m.status.HelpArea()
	notice := m.status.NoticeArea()
	if !notice.Empty() && rect.Min.Y < notice.Max.Y {
		rect.Min.Y = min(max(rect.Min.Y, notice.Max.Y), rect.Max.Y)
	}
	return rect
}

// clickStatusHelp executes the short-help hint under the pointer by
// synthesizing the binding's key press and routing it through the key
// handler, so focus and state logic is shared with the keyboard. Semantic
// actions remain as a fallback for bindings whose key cannot be parsed.
func (m *UI) clickStatusHelp(x, y int) tea.Cmd {
	if m.status == nil || m.dialog.HasDialogs() {
		return nil
	}
	if m.status.ShowingAll() {
		m.invalidateFrames()
		return m.openHelpDialog()
	}
	binding, ok := m.status.HelpBindingAt(x, y)
	if !ok {
		return nil
	}
	if msg, ok := keyPressMsgFromBinding(binding); ok {
		m.clearChatHover()
		return m.handleKeyPressMsg(msg)
	}
	switch m.HelpHintAction(binding) {
	case helpHintOpenHelp:
		m.invalidateFrames()
		return m.openHelpDialog()
	case helpHintToggleDetails:
		return m.toggleSessionDetails()
	}
	return nil
}

// clickStatusNotice opens the full detail view for an error or warning
// notice, which the one-line status bar can only summarize.
func (m *UI) clickStatusNotice() tea.Cmd {
	if m.status == nil || !m.status.CanExpand() {
		return nil
	}
	msg := m.status.CurrentMsg()
	title := "Error Details"
	if msg.Type == util.InfoTypeWarn {
		title = "Warning Details"
	}
	return util.CmdHandler(infoDialogMsg{title: title, body: util.SanitizeText(msg.Msg)})
}

// HelpHintAction maps a rendered short-help binding to the pointer action it
// triggers. Only hints backed by an existing UI action are clickable.
func (m *UI) HelpHintAction(b key.Binding) helpHintAction {
	sameKeys := func(a key.Binding) bool {
		keys := b.Keys()
		return len(keys) > 0 && slices.Equal(keys, a.Keys())
	}
	switch {
	case sameKeys(m.keyMap.Help):
		return helpHintOpenHelp
	case m.isCompact && sameKeys(m.keyMap.Chat.Details):
		return helpHintToggleDetails
	default:
		return helpHintNone
	}
}

// toggleSessionDetails toggles the compact details overlay through the same
// state as the ctrl+d key binding and the header/status hints.
func (m *UI) toggleSessionDetails() tea.Cmd {
	if !m.isCompact {
		return nil
	}
	m.detailsOpen = !m.detailsOpen
	if !m.detailsOpen {
		m.detailsHoverFile = 0
		m.detailsPanelArea = image.Rectangle{}
		m.detailsFileRects = m.detailsFileRects[:0]
	}
	m.updateLayoutAndSize()
	m.invalidateFrames()
	return nil
}

// setHeaderHintHover updates the compact ctrl+d hint's pointer affordance,
// reporting whether it changed.
func (m *UI) setHeaderHintHover(hovered bool) bool {
	if m.headerHintHovered == hovered {
		return false
	}
	m.headerHintHovered = hovered
	m.invalidateFrames()
	return true
}

// detailsFileAt maps a screen point onto the modified-file row painted by
// the details overlay, or -1 when it hits none.
func (m *UI) detailsFileAt(x, y int) int {
	p := image.Pt(x, y)
	for i, rect := range m.detailsFileRects {
		if p.In(rect) {
			return i
		}
	}
	return -1
}

// setDetailsFileHover updates the highlighted details file row (0-based,
// -1 for none), reporting whether it changed.
func (m *UI) setDetailsFileHover(index int, leave bool) bool {
	hover := index + 1
	if leave {
		hover = 0
	}
	if hover == m.detailsHoverFile {
		return false
	}
	m.detailsHoverFile = hover
	m.invalidateFrames()
	return true
}

// closeSessionDetails dismisses the compact details overlay and relays out.
func (m *UI) closeSessionDetails() {
	m.detailsOpen = false
	m.detailsHoverFile = 0
	m.detailsPanelArea = image.Rectangle{}
	m.detailsFileRects = m.detailsFileRects[:0]
	m.updateLayoutAndSize()
	m.invalidateFrames()
}

// handleChatHover maps a motion event to a chat item and updates the hover
// state. Only the target change forces a repaint; cell changes inside the
// same card are carried by the chat's render state, and dropped events keep
// the previous frame. Motion that leaves the chat clears the hover.
func (m *UI) handleChatHover(msg tea.MouseMotionMsg) {
	if !m.mouseHover || m.chat == nil {
		return
	}

	// The jump-to-end pill sits over the transcript but is its own target:
	// highlight it instead of the message underneath.
	if m.backToBottomHit(msg.X, msg.Y) {
		changed := false
		if !m.backToBottomHovered {
			m.backToBottomHovered = true
			changed = true
		}
		if m.chat.ClearHover() {
			changed = true
		}
		if changed {
			m.invalidateFrames()
		}
		m.lastHover = time.Now()
		m.markScrollOnly()
		return
	}
	if m.backToBottomHovered {
		m.backToBottomHovered = false
		m.invalidateFrames()
	}

	pt := image.Pt(msg.X, msg.Y)
	if pt.In(m.layout.sidebar) {
		m.handleSidebarHover(pt)
		return
	}
	inChat := pt.In(m.layout.main)
	if !inChat {
		m.clearChatHover()
		return
	}

	now := time.Now()
	x := pt.X - m.layout.main.Min.X
	y := pt.Y - m.layout.main.Min.Y
	// Drop intermediate motion while the pointer stays over the same item.
	// Crossing into another item (or into a gap) is applied immediately so
	// a fast flick that stops does not leave a stale highlight behind.
	if !m.lastHover.IsZero() && now.Sub(m.lastHover) < hoverThrottle &&
		m.chat.HoverTargetAt(x, y) == m.chat.HoverTargetID() {
		m.markScrollOnly()
		return
	}
	m.lastHover = now

	if m.chat.SetHover(x, y) {
		m.invalidateFrames()
		// Hover wins visually: resting on a different message drops the
		// keyboard cursor rather than moving it to the pointer.
		m.chat.ClearMessageFocusIfHoveredElsewhere()
	}
	// Hover is the only thing this update changed; the chat's render state
	// (including the tooltip cell) keys the cached frames.
	m.markScrollOnly()
}

// clearChatHover drops the chat hover highlight and tooltip, and the
// sidebar file highlight, if any.
func (m *UI) clearChatHover() {
	m.lastHover = time.Time{}
	changed := false
	if m.chat != nil && m.chat.ClearHover() {
		changed = true
	}
	if m.sidebarHoverFile != 0 {
		m.sidebarHoverFile = 0
		changed = true
	}
	if m.sidebarHoverSubagent != 0 {
		m.sidebarHoverSubagent = 0
		changed = true
	}
	if m.sidebarHoverJob != 0 {
		m.sidebarHoverJob = 0
		changed = true
	}
	if m.sidebarHoverGoal {
		m.sidebarHoverGoal = false
		changed = true
	}
	if m.backToBottomHovered {
		m.backToBottomHovered = false
		changed = true
	}
	if changed {
		m.invalidateFrames()
	}
}

// sidebarFileAt maps a screen cell to the modified-file row under it, or -1.
// The sidebar is virtually scrolled, so the visible row is offset into the
// cached content.
func (m *UI) sidebarFileAt(x, y int) int {
	if m.sidebarContentRect.Empty() || !image.Pt(x, y).In(m.sidebarContentRect) {
		return -1
	}
	line := m.sidebarOffset + (y - m.sidebarContentRect.Min.Y)
	for i, row := range m.sidebarFileRows {
		if row == line {
			return i
		}
	}
	return -1
}

// handleSidebarHover highlights the child or modified-file row under the
// pointer. Unavailable child rows never highlight.
func (m *UI) handleSidebarHover(pt image.Point) {
	if m.chat != nil && m.chat.ClearHover() {
		m.invalidateFrames()
	}
	m.lastHover = time.Time{}
	fileHover := m.sidebarFileAt(pt.X, pt.Y) + 1
	subagentHover := 0
	if index := m.sidebarSubagentAt(pt.X, pt.Y); index >= 0 &&
		m.subagentOpenBlockReason(m.sessionSubagents[index]) == "" {
		subagentHover = index + 1
	}
	jobHover := m.sidebarJobAt(pt.X, pt.Y) + 1
	goalHover := m.sidebarGoalAt(pt.X, pt.Y)
	// A file row wins if regions ever overlap, then a child row, matching
	// the router's registration order.
	if fileHover > 0 {
		subagentHover = 0
		jobHover = 0
		goalHover = false
	} else if subagentHover > 0 {
		fileHover = 0
		jobHover = 0
		goalHover = false
	} else if jobHover > 0 {
		fileHover = 0
		goalHover = false
	} else if goalHover {
		fileHover = 0
		subagentHover = 0
		jobHover = 0
	}
	if fileHover != m.sidebarHoverFile {
		m.sidebarHoverFile = fileHover
		m.invalidateFrames()
	}
	if subagentHover != m.sidebarHoverSubagent {
		m.sidebarHoverSubagent = subagentHover
		m.invalidateFrames()
	}
	if jobHover != m.sidebarHoverJob {
		m.sidebarHoverJob = jobHover
		m.invalidateFrames()
	}
	if goalHover != m.sidebarHoverGoal {
		m.sidebarHoverGoal = goalHover
		m.invalidateFrames()
	}
	m.markScrollOnly()
}

// drawBackToBottom paints the floating jump-to-end affordance while the
// transcript is scrolled away from the bottom. It sits over the last chat
// row, right-aligned, so it never moves the content or the scrollbar.
func (m *UI) drawBackToBottom(scr uv.Screen, area image.Rectangle) {
	m.backToBottomArea = image.Rectangle{}
	if m.chat == nil || !m.chat.HasContent() || m.chat.AtBottom() {
		m.backToBottomHovered = false
		return
	}
	sty := m.com.Styles.Chat.BackToBottom
	if m.backToBottomHovered {
		sty = m.com.Styles.Chat.BackToBottomHovered
	}
	view := sty.Render("↓ Back to bottom")
	w, h := lipgloss.Size(view)
	if w <= 0 || h <= 0 || w+2 > area.Dx() {
		return
	}
	x := area.Max.X - w - 1
	y := area.Max.Y - h
	m.backToBottomArea = image.Rect(x, y, x+w, y+h)
	uv.NewStyledString(view).Draw(scr, m.backToBottomArea)
}

// backToBottomVisible reports whether the indicator is on screen this frame.
func (m *UI) backToBottomVisible() bool {
	return !m.backToBottomArea.Empty()
}

// backToBottomHit reports whether a screen point is on the indicator.
func (m *UI) backToBottomHit(x, y int) bool {
	return m.backToBottomVisible() && image.Pt(x, y).In(m.backToBottomArea)
}

// hoverTooltipEnabled gates the floating tooltip painted near the pointer
// over hoverable tool cards and images. It is off while the tooltip design
// is under revision. Hover tracking, hover accents, and the tooltip content
// builders (Chat.HoverTooltip, HoverInfo, ImageHoverInfo) stay in place, so
// setting it back to true restores the tooltip without any other change.
const hoverTooltipEnabled = false

// drawHoverTooltip paints the hover tooltip over the chat area, near the
// pointer and clamped inside the viewport. It draws above the transcript
// but below dialogs, which are painted later. Painting is skipped entirely
// while hoverTooltipEnabled is false; hover accents are unaffected because
// they are rendered by the chat items themselves.
func (m *UI) drawHoverTooltip(scr uv.Screen, area image.Rectangle) {
	if !hoverTooltipEnabled {
		return
	}
	if !m.mouseHover || m.chat == nil || m.dialog.HasDialogs() {
		return
	}
	pt, ok := m.chat.HoverPoint()
	if !ok {
		return
	}
	tip, ok := m.chat.HoverTooltip(area.Dx())
	if !ok {
		return
	}
	w, h := lipgloss.Width(tip), lipgloss.Height(tip)
	if w > area.Dx() || h > area.Dy() {
		return
	}
	origin := tooltipOrigin(image.Pt(area.Min.X+pt.X, area.Min.Y+pt.Y), w, h, area)
	uv.NewStyledString(tip).Draw(scr, image.Rect(origin.X, origin.Y, origin.X+w, origin.Y+h))
}

// tooltipOrigin picks the top-left cell for a tooltip of size (w, h) placed
// just below-right of the cursor, clamped so it stays inside area. When the
// tooltip is larger than the area it is pinned to the top-left corner (the
// caller is expected to size it to fit).
func tooltipOrigin(cursor image.Point, w, h int, area image.Rectangle) image.Point {
	x, y := cursor.X+1, cursor.Y+1
	if x+w > area.Max.X {
		x = area.Max.X - w
	}
	if y+h > area.Max.Y {
		y = area.Max.Y - h
	}
	x = max(x, area.Min.X)
	y = max(y, area.Min.Y)
	return image.Pt(x, y)
}

// View renders the UI model's view.
func (m *UI) View() tea.View {
	var v tea.View
	v.AltScreen = true
	if !m.isTransparent {
		v.BackgroundColor = m.com.Styles.Background
	}
	v.ReportFocus = m.caps.ReportFocusEvents
	v.WindowTitle = m.windowTitle()

	key, cacheable := m.currentFrameKey()
	if cacheable {
		if content, cursor, ok := m.frames.get(key); ok {
			v.Content = content
			v.Cursor = cursor
			// Serve the mode from the regions kept by the frame this hit
			// was rendered from; no Draw runs for a cached frame.
			v.MouseMode = m.viewMouseMode()
			m.applyTerminalStatus(&v)
			return v
		}
	}

	canvas := uv.NewScreenBuffer(m.width, m.height)
	v.Cursor = m.Draw(canvas, canvas.Bounds())
	// Decide the reporting mode after Draw so it describes this frame's
	// regions instead of lagging one frame behind.
	v.MouseMode = m.viewMouseMode()

	content := strings.ReplaceAll(canvas.Render(), "\r\n", "\n") // normalize newlines
	contentLines := strings.Split(content, "\n")
	for i, line := range contentLines {
		// Trim trailing spaces for concise rendering
		contentLines[i] = strings.TrimRight(line, " ")
	}

	content = strings.Join(contentLines, "\n")

	v.Content = content
	if cacheable {
		m.storeFrame(key, content, v.Cursor)
	}
	m.applyTerminalStatus(&v)

	return v
}

// applyTerminalStatus attaches the program status, how to resume Crush, and
// the terminal progress bar while the agent is busy. Kept outside the frame
// cache so the randomized progress value stays fresh.
func (m *UI) applyTerminalStatus(v *tea.View) {
	v.ProgramStatus = m.programStatus()
	v.ProgramResume = m.programResume()
	if m.progressBarEnabled && m.sendProgressBar && m.isAgentBusy() {
		// HACK: use a random percentage to prevent ghostty from hiding it
		// after a timeout.
		v.ProgressBar = tea.NewProgressBar(tea.ProgressBarIndeterminate, rand.Intn(100))
	}
}

// ShortHelp implements [help.KeyMap].
func (m *UI) ShortHelp() []key.Binding {
	var binds []key.Binding
	k := &m.keyMap

	// When an inline editor is active, show its help.
	if m.activeInline != nil {
		if m.focus == uiFocusEditor {
			return m.activeInline.ShortHelp()
		}
		return []key.Binding{
			m.inlineFocusHelp(),
			k.Chat.UpDown,
			k.Chat.PageUp,
			k.Chat.PageDown,
		}
	}

	tab := k.Tab
	commands := k.Commands
	if m.focus == uiFocusEditor && m.textarea.Value() == "" {
		commands.SetHelp("/ or ctrl+p", "commands")
	}

	// Show the focused context's own actions first, then shared controls,
	// with quit and help always last.
	switch m.state {
	case uiInitialize:
	case uiChat:
		// Show cancel binding if agent is busy.
		if m.isAgentBusy() {
			cancelBinding := k.Chat.Cancel
			if m.isCanceling {
				cancelBinding.SetHelp("esc", "press again to cancel")
			} else if m.queueCount() > 0 {
				cancelBinding.SetHelp("esc", "clear queue")
			}
			binds = append(binds, cancelBinding)
		}

		switch m.focus {
		case uiFocusEditor:
			tab.SetHelp("tab", "focus chat")
		case uiFocusDock:
			tab.SetHelp("tab", "focus editor")
		default:
			if m.btwDockVisible() {
				tab.SetHelp("tab", "focus BTW")
			} else {
				tab.SetHelp("tab", "focus editor")
			}
		}

		switch m.focus {
		case uiFocusEditor:
			binds = append(
				binds,
				tab,
				k.Editor.Newline,
				commands,
				k.Models,
				k.ShiftTab,
			)
			if m.canToggleSidebar() {
				binds = append(binds, k.Chat.ToggleSidebar)
			}
			if m.isCompact {
				binds = append(binds, k.Chat.Details)
			}
		case uiFocusSidebar:
			binds = append(
				binds,
				tab,
				k.Chat.UpDown,
				k.Chat.FocusChat,
				commands,
				k.Models,
				k.ShiftTab,
			)
			if len(m.sessionJobs) > 0 {
				openJob := k.Chat.Activate
				openJob.SetHelp("enter", "open job")
				binds = append(binds, openJob)
			} else if m.sessionGoal != nil {
				openGoal := k.Chat.Activate
				openGoal.SetHelp("enter", "open goal")
				binds = append(binds, openGoal)
			}
			if m.canToggleSidebar() {
				binds = append(binds, k.Chat.ToggleSidebar)
			}
			if m.isCompact {
				binds = append(binds, k.Chat.Details)
			}
		case uiFocusMain:
			binds = append(
				binds,
				tab,
				k.Chat.Copy,
				k.Chat.UpDown,
				k.Chat.UpDownOneItem,
				k.Chat.PageUp,
				k.Chat.PageDown,
				k.Chat.FocusMessage,
				k.Chat.Activate,
				k.Chat.Actions,
			)
			if m.pillsExpanded && hasIncompleteTodos(m.session.Todos) && m.queueCount() > 0 {
				binds = append(binds, k.Chat.PillLeft)
			}
			if m.queuePanelFocused() {
				binds = append(binds, k.Chat.PillUp, k.Chat.QueueEdit, k.Chat.QueueRemove, k.Chat.QueueClear)
				if m.nativeQueueSelectedCanSteer() {
					binds = append(binds, k.Chat.QueueSteer)
				}
			}
			binds = append(
				binds,
				k.ShiftTab,
				commands,
				k.Models,
			)
			if m.canToggleSidebar() {
				binds = append(binds, k.Chat.ToggleSidebar)
			}
			if m.isCompact {
				binds = append(binds, k.Chat.Details)
			}
		case uiFocusDock:
			binds = append(binds, m.btwDockStatusHelp()...)
			binds = append(binds, tab)
		default:
			binds = append(
				binds,
				tab,
				k.ShiftTab,
				commands,
				k.Models,
			)
			if m.isCompact {
				binds = append(binds, k.Chat.Details)
			}
			if m.canToggleSidebar() {
				binds = append(binds, k.Chat.ToggleSidebar)
			}
		}
	default:
		// TODO: other states
		// if m.session == nil {
		// no session selected
		binds = append(binds,
			tab,
			k.Editor.Newline,
			commands,
			k.Models,
			k.ShiftTab,
		)
	}

	binds = append(
		binds,
		k.Quit,
		k.Help,
	)

	return binds
}

// FullHelp implements [help.KeyMap].
func (m *UI) FullHelp() [][]key.Binding {
	// When an inline editor is active, show its help.
	if m.activeInline != nil {
		if m.focus == uiFocusEditor {
			return [][]key.Binding{m.activeInline.ShortHelp()}
		}
		return [][]key.Binding{
			{m.inlineFocusHelp()},
			{
				m.keyMap.Chat.UpDown,
				m.keyMap.Chat.UpDownOneItem,
				m.keyMap.Chat.PageUp,
				m.keyMap.Chat.PageDown,
			},
			{
				m.keyMap.Chat.HalfPageUp,
				m.keyMap.Chat.HalfPageDown,
				m.keyMap.Chat.Home,
				m.keyMap.Chat.End,
			},
		}
	}

	var binds [][]key.Binding
	k := &m.keyMap
	help := k.Help
	help.SetHelp("ctrl+g", "less")
	hasSession := m.hasSession()
	commands := k.Commands
	if m.focus == uiFocusEditor && m.textarea.Value() == "" {
		commands.SetHelp("/ or ctrl+p", "commands")
	}

	switch m.state {
	case uiInitialize:
	case uiChat:
		// Show cancel binding if agent is busy.
		if m.isAgentBusy() {
			cancelBinding := k.Chat.Cancel
			if m.isCanceling {
				cancelBinding.SetHelp("esc", "press again to cancel")
			} else if m.queueCount() > 0 {
				cancelBinding.SetHelp("esc", "clear queue")
			}
			binds = append(binds, []key.Binding{cancelBinding})
		}

		mainBinds := []key.Binding{}
		tab := k.Tab
		switch m.focus {
		case uiFocusEditor:
			tab.SetHelp("tab", "focus chat")
		case uiFocusDock:
			tab.SetHelp("tab", "focus editor")
		default:
			if m.btwDockVisible() {
				tab.SetHelp("tab", "focus BTW")
			} else {
				tab.SetHelp("tab", "focus editor")
			}
		}

		mainBinds = append(
			mainBinds,
			tab,
			k.ShiftTab,
			commands,
			k.Models,
			k.Sessions,
			k.ToggleYolo,
		)
		if m.isCompact {
			mainBinds = append(mainBinds, k.Chat.Details)
		}
		if hasSession {
			mainBinds = append(mainBinds, k.Chat.NewSession, k.Chat.EndFollow)
		}
		if m.canToggleSidebar() {
			mainBinds = append(mainBinds, k.Chat.ToggleSidebar)
		}

		binds = append(binds, mainBinds)

		switch m.focus {
		case uiFocusEditor:
			editorBinds := []key.Binding{
				k.Editor.Newline,
				k.Editor.MentionFile,
				k.Editor.OpenEditor,
				k.Editor.PasteText,
				k.Editor.SelectAll,
				k.Editor.CopySelection,
				k.Editor.CutSelection,
			}
			if m.currentModelSupportsImages() {
				editorBinds = append(editorBinds, k.Editor.AddImage, k.Editor.PasteImage)
			}
			binds = append(binds, editorBinds)
		case uiFocusSidebar:
			binds = append(
				binds,
				[]key.Binding{
					k.Chat.UpDown,
				},
				[]key.Binding{
					k.Chat.FocusChat,
				},
				[]key.Binding{
					k.Chat.Home,
					k.Chat.End,
				},
			)
			if len(m.sessionJobs) > 0 {
				openJob := k.Chat.Activate
				openJob.SetHelp("enter", "open job")
				binds = append(binds, []key.Binding{openJob})
			}
		case uiFocusDock:
			if d := m.btwPanel; d != nil {
				binds = append(binds, d.DockFullHelp()...)
			}
		case uiFocusMain:
			binds = append(
				binds,
				[]key.Binding{
					k.Chat.UpDown,
					k.Chat.UpDownOneItem,
					k.Chat.PageUp,
					k.Chat.PageDown,
				},
				[]key.Binding{
					k.Chat.HalfPageUp,
					k.Chat.HalfPageDown,
					k.Chat.Home,
					k.Chat.End,
					k.Chat.EndFollow,
					k.Chat.FocusSidebar,
				},
				[]key.Binding{
					k.Chat.FocusMessage,
					k.Chat.Activate,
					k.Chat.Actions,
					k.Chat.Copy,
					k.Chat.ClearHighlight,
				},
			)
			if m.pillsExpanded && hasIncompleteTodos(m.session.Todos) && m.queueCount() > 0 {
				binds = append(binds, []key.Binding{k.Chat.PillLeft})
			}
			if m.queuePanelFocused() {
				queueBinds := []key.Binding{k.Chat.PillUp, k.Chat.PillDown, k.Chat.QueueEdit, k.Chat.QueueRemove, k.Chat.QueueClear}
				if m.nativeQueueSelectedCanSteer() {
					queueBinds = append([]key.Binding{k.Chat.QueueSteer}, queueBinds...)
				}
				binds = append(binds, queueBinds)
			}
		}
	default:
		if m.session == nil {
			// no session selected
			binds = append(
				binds,
				[]key.Binding{
					k.ShiftTab,
					commands,
					k.Models,
					k.Sessions,
					k.ToggleYolo,
				},
			)
			editorBinds := []key.Binding{
				k.Editor.Newline,
				k.Editor.MentionFile,
				k.Editor.OpenEditor,
				k.Editor.PasteText,
				k.Editor.SelectAll,
				k.Editor.CopySelection,
				k.Editor.CutSelection,
			}
			if m.currentModelSupportsImages() {
				editorBinds = append(editorBinds, k.Editor.AddImage, k.Editor.PasteImage)
			}
			binds = append(binds, editorBinds)
		}
	}

	binds = append(
		binds,
		[]key.Binding{
			help,
			k.Quit,
		},
	)

	return binds
}

// inlineFocusHelp returns the Tab binding used to restore a blurred inline
// editor. Collapsible editors provide context-specific wording.
func (m *UI) inlineFocusHelp() key.Binding {
	tab := m.keyMap.Tab
	description := "focus editor"
	if collapsed, ok := m.activeInline.(dialog.CollapsibleInlineEditor); ok {
		description = collapsed.CollapsedHelp()
	}
	tab.SetHelp("tab", description)
	return tab
}

// currentModelSupportsImages reports whether attachments may be offered.
// ACP does not advertise model capabilities, so the frontend sends them and
// lets the agent reject what it cannot use.
func (m *UI) currentModelSupportsImages() bool { return true }

// currentModelSupportsAudio is the audio counterpart of
// currentModelSupportsImages.
func (m *UI) currentModelSupportsAudio() bool { return true }

// currentModelMaxAttachments returns the maximum number of attachments the
// current model accepts. ACP does not advertise a limit, so zero means the
// frontend imposes none.
func (m *UI) currentModelMaxAttachments() int { return 0 }

// attachmentsLimitReached reports whether the current model's attachment
// limit is already exhausted by the pending attachments.
func (m *UI) attachmentsLimitReached() bool {
	max := m.currentModelMaxAttachments()
	return max > 0 && len(m.attachments.List()) >= max
}

// toggleCompactMode toggles compact mode between uiChat and uiChatCompact
// states. It is purely a client layout preference: ACP has no
// client-requested context compaction, so this never sends anything to the
// agent. If the agent ever exposes compaction, that must be a separate
// command and action.
func (m *UI) toggleCompactMode() tea.Cmd {
	m.forceCompactMode = !m.forceCompactMode

	err := m.com.Workspace.SetCompactMode(config.ScopeGlobal, m.forceCompactMode)
	if err != nil {
		return util.ReportError(err)
	}

	var cmds []tea.Cmd
	if m.forceCompactMode && m.focus == uiFocusSidebar {
		// The sidebar is going away, so focus the editor again to keep key
		// events routed somewhere useful.
		m.sidebarScrollbarVisible = false
		if m.activeInline != nil {
			m.focusActiveInline(uiFocusEditor)
		} else {
			m.focus = uiFocusEditor
			cmds = append(cmds, m.textarea.Focus())
		}
	}

	m.updateLayoutAndSize()
	if cmd := m.syncSideQuestionPresentation(); cmd != nil {
		cmds = append(cmds, cmd)
	}

	return tea.Batch(cmds...)
}

// canToggleSidebar reports whether the sidebar can be shown right now, i.e.
// a chat session is active and the terminal is large enough for the full
// layout.
func (m *UI) canToggleSidebar() bool {
	return m.state == uiChat && m.hasSession() &&
		m.width >= compactModeWidthBreakpoint &&
		m.height >= compactModeHeightBreakpoint
}

// updateLayoutAndSize updates the layout and sizes of UI components.
func (m *UI) updateLayoutAndSize() {
	// Determine if we should be in compact mode
	if m.state == uiChat {
		if m.forceCompactMode {
			m.isCompact = true
		} else if m.width < compactModeWidthBreakpoint || m.height < compactModeHeightBreakpoint {
			m.isCompact = true
		} else {
			m.isCompact = false
		}
	}

	// First pass sizes components from their current heights.
	previousInlineHeight := -1
	if m.activeInline != nil {
		previousInlineHeight = m.activeInline.Height(m.editorContentWidth())
	}
	m.layout = m.generateLayout(m.width, m.height)
	prevHeight := m.textarea.Height()
	m.updateSize()

	// SetWidth can change textarea or inline-editor height due to soft-wrap
	// recalculation. If that happens, reconcile once with the new height.
	inlineHeightChanged := m.activeInline != nil &&
		m.activeInline.Height(m.editorContentWidth()) != previousInlineHeight
	if m.textarea.Height() != prevHeight || inlineHeightChanged {
		m.layout = m.generateLayout(m.width, m.height)
		m.updateSize()
	}
}

// handleTextareaHeightChange checks whether the textarea height changed and,
// if so, recalculates the layout. When the chat is in follow mode it keeps
// the view scrolled to the bottom. The returned command, if non-nil, must be
// batched by the caller.
func (m *UI) handleTextareaHeightChange(prevHeight int) tea.Cmd {
	if m.textarea.Height() == prevHeight {
		return nil
	}
	m.updateLayoutAndSize()
	if m.state == uiChat && m.chat.Follow() {
		m.chat.ScrollToBottom()
	}
	return nil
}

// updateTextarea updates the textarea for msg and then reconciles layout if
// the textarea height changed as a result.
func (m *UI) updateTextarea(msg tea.Msg) tea.Cmd {
	return m.updateTextareaWithPrevHeight(msg, m.textarea.Height())
}

// updateTextareaWithPrevHeight is for cases when the height of the layout may
// have changed.
//
// Particularly, it's for cases where the textarea changes before
// textarea.Update is called (for example, SetValue, Reset, and InsertRune). We
// pass the height from before those changes took place so we can compare
// "before" vs "after" sizing and recalculate the layout if the textarea grew
// or shrank.
func (m *UI) updateTextareaWithPrevHeight(msg tea.Msg, prevHeight int) tea.Cmd {
	ta, cmd := m.textarea.Update(msg)
	m.textarea = ta
	return tea.Batch(cmd, m.handleTextareaHeightChange(prevHeight))
}

// updateSize updates the sizes of UI components based on the current layout.
func (m *UI) updateSize() {
	m.invalidateFrames()

	// Set status width
	m.status.SetWidth(m.layout.status.Dx())

	m.chat.SetSize(m.layout.main.Dx(), m.layout.main.Dy())
	m.textarea.MaxHeight = TextareaMaxHeight
	m.textarea.SetWidth(m.layout.editor.Dx())
	if resizable, ok := m.activeInline.(dialog.ResizableInlineEditor); ok {
		resizable.SetWidth(m.layout.editor.Dx())
	}
	m.renderPills()

	// Handle different app states
	switch m.state {
	case uiChat:
		if !m.isCompact {
			m.cacheSidebarLogo(m.layout.sidebar.Dx())
		}
	}
}

// generateLayout calculates the layout rectangles for all UI components based
// on the current UI state and terminal dimensions.
func (m *UI) generateLayout(w, h int) uiLayout {
	// The screen area we're working with
	area := image.Rect(0, 0, w, h)

	// The help height
	helpHeight := 1
	// The editor height: textarea height + margin for attachments and bottom spacing.
	// When an inline editor is active, use its height instead.
	editorHeight := m.textarea.Height() + m.editorAttachmentsHeight() +
		m.bangWarningHeight() + 1
	if m.activeInline != nil {
		// The editor content width depends only on terminal width
		// and layout (not on editor height), so passing the current
		// frame's width to Height() keeps layout in sync with the
		// width Draw will use, preventing flicker during fast resize.
		editorWidth := m.editorContentWidth()
		if collapsed, ok := m.collapsedInlineEditor(); ok {
			editorHeight = collapsed.CollapsedHeight() + 1
		} else {
			editorHeight = m.activeInline.Height(editorWidth)
		}
	}
	// The sidebar width
	sidebarWidth := 32
	// The header height
	const landingHeaderHeight = 4

	var helpKeyMap help.KeyMap = m
	if m.status != nil && m.status.ShowingAll() {
		for _, row := range helpKeyMap.FullHelp() {
			helpHeight = max(helpHeight, len(row))
		}
	}

	// Add app margins
	var appRect, helpRect image.Rectangle
	layout.Vertical(
		layout.Len(area.Dy()-helpHeight),
		layout.Fill(1),
	).Split(area).Assign(&appRect, &helpRect)
	appRect.Min.Y += 1
	appRect.Max.Y -= 1
	helpRect.Min.Y -= 1
	appRect.Min.X += 1
	appRect.Max.X -= 1

	if slices.Contains([]uiState{uiInitialize, uiLanding}, m.state) {
		// extra padding on left and right for these states
		appRect.Min.X += 1
		appRect.Max.X -= 1
	}

	uiLayout := uiLayout{
		area:   area,
		status: helpRect,
	}

	// Handle different app states
	switch m.state {
	case uiInitialize:
		// Layout
		//
		// header
		// ------
		// main
		// ------
		// help

		var headerRect, mainRect image.Rectangle
		layout.Vertical(
			layout.Len(landingHeaderHeight),
			layout.Fill(1),
		).Split(appRect).Assign(&headerRect, &mainRect)
		uiLayout.header = headerRect
		uiLayout.main = mainRect

	case uiLanding:
		// Layout
		//
		// header
		// ------
		// main
		// ------
		// editor
		// ------
		// help
		var headerRect, mainRect image.Rectangle
		layout.Vertical(
			layout.Len(landingHeaderHeight),
			layout.Fill(1),
		).Split(appRect).Assign(&headerRect, &mainRect)
		var editorRect image.Rectangle
		layout.Vertical(
			layout.Len(mainRect.Dy()-editorHeight),
			layout.Fill(1),
		).Split(mainRect).Assign(&mainRect, &editorRect)
		// Remove extra padding from editor (but keep it for header and main)
		editorRect.Min.X -= 1
		editorRect.Max.X += 1
		uiLayout.header = headerRect
		uiLayout.main = mainRect
		uiLayout.editor = editorRect

	case uiChat:
		if m.isCompact {
			// Layout
			//
			// compact-header
			// ------
			// main
			// ------
			// editor
			// ------
			// help
			const compactHeaderHeight = 1
			var headerRect, mainRect image.Rectangle
			layout.Vertical(
				layout.Len(compactHeaderHeight),
				layout.Fill(1),
			).Split(appRect).Assign(&headerRect, &mainRect)
			detailsHeight := min(sessionDetailsMaxHeight, area.Dy()-1) // One row for the header
			var sessionDetailsArea image.Rectangle
			layout.Vertical(
				layout.Len(detailsHeight),
				layout.Fill(1),
			).Split(appRect).Assign(&sessionDetailsArea, new(image.Rectangle))
			uiLayout.sessionDetails = sessionDetailsArea
			uiLayout.sessionDetails.Min.Y += compactHeaderHeight // adjust for header
			// Add one line gap between header and main content
			mainRect.Min.Y += 1
			var editorRect image.Rectangle
			layout.Vertical(
				layout.Len(mainRect.Dy()-editorHeight),
				layout.Fill(1),
			).Split(mainRect).Assign(&mainRect, &editorRect)
			mainRect.Max.X -= 1 // Add padding right
			uiLayout.header = headerRect
			pillsHeight := m.pillsAreaHeightForWidth(mainRect.Dx())
			if pillsHeight > 0 {
				pillsHeight = min(pillsHeight, mainRect.Dy())
				var chatRect, pillsRect image.Rectangle
				layout.Vertical(
					layout.Len(mainRect.Dy()-pillsHeight),
					layout.Fill(1),
				).Split(mainRect).Assign(&chatRect, &pillsRect)
				uiLayout.main = chatRect
				uiLayout.pills = pillsRect
			} else {
				uiLayout.main = mainRect
			}
			// Add bottom margin to main
			uiLayout.main.Max.Y -= 1
			uiLayout.editor = editorRect
		} else {
			// Layout
			//
			// ------|---
			// main  |
			// ------| side
			// editor|
			// ------|
			// help  |

			var mainRect, sideRect image.Rectangle
			layout.Horizontal(
				layout.Len(appRect.Dx()-sidebarWidth),
				layout.Fill(1),
			).Split(appRect).Assign(&mainRect, &sideRect)
			sideRect.Max.Y = helpRect.Max.Y - 1
			uiLayout.status.Max.X = mainRect.Max.X
			// Add padding left
			sideRect.Min.X += 1
			var editorRect image.Rectangle
			layout.Vertical(
				layout.Len(mainRect.Dy()-editorHeight),
				layout.Fill(1),
			).Split(mainRect).Assign(&mainRect, &editorRect)
			mainRect.Max.X -= 1 // Add padding right
			uiLayout.sidebar = sideRect
			pillsHeight := m.pillsAreaHeightForWidth(mainRect.Dx())
			if pillsHeight > 0 {
				pillsHeight = min(pillsHeight, mainRect.Dy())
				var chatRect, pillsRect image.Rectangle
				layout.Vertical(
					layout.Len(mainRect.Dy()-pillsHeight),
					layout.Fill(1),
				).Split(mainRect).Assign(&chatRect, &pillsRect)
				uiLayout.main = chatRect
				uiLayout.pills = pillsRect
			} else {
				uiLayout.main = mainRect
			}
			// Add bottom margin to main
			uiLayout.main.Max.Y -= 1
			uiLayout.editor = editorRect
		}
	}

	// The full-screen BTW scene replaces the workspace while keeping the
	// status/help layer. Its rectangle spans the sidebar slot so it is as
	// wide as the normal chat plus composer.
	if m.state == uiChat && m.btwSceneVisible() {
		uiLayout.scene = image.Rect(
			uiLayout.main.Min.X,
			uiLayout.sidebar.Min.Y,
			uiLayout.sidebar.Max.X,
			uiLayout.editor.Max.Y,
		)
		uiLayout.status.Max.X = uiLayout.sidebar.Max.X
	}

	// Reserve the compact recap chrome row out of the chat area so the
	// auto recap never enters the transcript list.
	if m.state == uiChat && m.autoRecapActive() && uiLayout.main.Dx() >= 8 && uiLayout.main.Dy() > autoRecapRowHeight {
		uiLayout.recap = image.Rect(uiLayout.main.Min.X, uiLayout.main.Max.Y-autoRecapRowHeight, uiLayout.main.Max.X, uiLayout.main.Max.Y)
		uiLayout.main.Max.Y -= autoRecapRowHeight
	}

	return uiLayout
}

// uiLayout defines the positioning of UI elements.
type uiLayout struct {
	// area is the overall available area.
	area uv.Rectangle

	// header is the header shown in special cases
	// e.x when the sidebar is collapsed
	// or when in the landing page
	// or in init/config
	header uv.Rectangle

	// main is the area for the main pane. (e.x chat, configure, landing)
	main uv.Rectangle

	// pills is the area for the pills panel.
	pills uv.Rectangle

	// editor is the area for the editor pane.
	editor uv.Rectangle

	// sidebar is the area for the sidebar.
	sidebar uv.Rectangle

	// status is the area for the status view.
	status uv.Rectangle

	// session details is the area for the session details overlay in compact mode.
	sessionDetails uv.Rectangle

	// recap is the area for the auto-recap chrome row above the pills and
	// composer.
	recap uv.Rectangle

	// scene is the full-screen BTW reading scene, zero unless expanded.
	scene uv.Rectangle
}

func (m *UI) openEditor(value string) tea.Cmd {
	tmpfile, err := os.CreateTemp("", "msg_*.md")
	if err != nil {
		return util.ReportError(err)
	}
	tmpPath := tmpfile.Name()
	defer tmpfile.Close() //nolint:errcheck
	if _, err := tmpfile.WriteString(value); err != nil {
		return util.ReportError(err)
	}
	cmd, err := editor.Command(
		"crush",
		tmpPath,
		editor.AtPosition(
			m.textarea.Line()+1,
			m.textarea.Column()+1,
		),
	)
	if err != nil {
		return util.ReportError(err)
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		defer func() {
			_ = os.Remove(tmpPath)
		}()

		if err != nil {
			return util.ReportError(err)
		}
		return editorFileMsg(tmpPath)
	})
}

// openSessionFile hands a modified file to the user's external editor. It
// reuses the same editor launcher as the composer's external-editor command;
// the frontend has no dedicated in-app file viewer.
func (m *UI) openSessionFile(index int) tea.Cmd {
	if index < 0 || index >= len(m.sessionFiles) {
		return nil
	}
	path := m.sessionFiles[index].Path
	if path == "" {
		return nil
	}
	cmd, err := editor.Command("crush", path)
	if err != nil {
		return util.ReportError(err)
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		if err != nil {
			return util.ReportError(err)
		}
		return nil
	})
}

// editorFileMsg reads the file the external editor was supposed to write and
// turns it into the message that replaces the composer text. An emptied buffer
// yields an empty Text, which clears the composer just like deleting every
// character in-app does.
func editorFileMsg(path string) tea.Msg {
	content, err := os.ReadFile(path)
	if err != nil {
		return util.ReportError(err)
	}
	return openEditorMsg{
		Text: strings.TrimSpace(string(content)),
	}
}

// setPermissionMode writes mode to the workspace and through the
// permission-mode cache (no re-probe needed), then refreshes the editor
// prompt. Every permission-mode write goes through here, so the cache is
// never left trailing the workspace.
func (m *UI) setPermissionMode(mode permission.PermissionMode) {
	if m.sidebandPermissionPresetsActive() {
		// Sideband presets own the policy. Never send ACP session/set_mode
		// while they are active; keep the local presentation derived from
		// the current preset instead.
		m.syncSidebandPermissionPresentation()
		return
	}
	m.com.Workspace.PermissionSetMode(mode)
	m.permModeCache.set(mode)
	// Supersede any in-flight busy/permission probe: its result carries the
	// old generation and would otherwise overwrite the value we just wrote.
	// Bump the generation (rather than invalidateBusyCaches, which would
	// clear the fresh value) so applyBusyState's guard discards and
	// re-dispatches the stale probe.
	m.busyFetchGen++
	m.setEditorPrompt(mode)
}

// setYolo turns YOLO on or off. Turning it off goes all the way back to
// normal, so a sysadmin session that declines YOLO really does get its
// prompts back rather than landing one rung down.
func (m *UI) setYolo(on bool) {
	mode := permission.PermissionModeNormal
	if on {
		mode = permission.PermissionModeYolo
	}
	m.setPermissionMode(mode)
}

// toggleMode flips the permission mode between target and Normal. It reports
// whether target is now the active mode.
func (m *UI) toggleMode(target permission.PermissionMode) (enabled bool) {
	mode := permission.PermissionModeNormal
	if m.com.Workspace.PermissionMode() != target {
		mode = target
		enabled = true
	}
	m.setPermissionMode(mode)
	return enabled
}

// permissionModeName is the human-readable name for a permission mode.
func permissionModeName(mode permission.PermissionMode) string {
	switch mode {
	case permission.PermissionModeYolo:
		return "yolo"
	case permission.PermissionModeSysadmin:
		return "sysadmin"
	default:
		return "normal"
	}
}

// toggleModeAndReport flips the permission mode and announces where it
// landed. Reaching a mode from the command palette shows the same badge
// banner as reaching it from the Shift+Tab cycle, so one mode does not
// announce itself two different ways depending on the road in. Dropping
// back to normal is ordinary news and reads as such: it names the mode
// rather than saying "disabled", which is a lie when the toggle landed
// somewhere rather than switching something off.
func (m *UI) toggleModeAndReport(target permission.PermissionMode) tea.Cmd {
	if !m.toggleMode(target) {
		return util.ReportInfo("Permission mode: " + permissionModeName(permission.PermissionModeNormal))
	}
	switch target {
	case permission.PermissionModeSysadmin:
		return util.CmdHandler(util.InfoMsg{Type: util.InfoTypeSysadmin, Msg: sysadminModeBannerMsg})
	case permission.PermissionModeYolo:
		return util.CmdHandler(util.InfoMsg{Type: util.InfoTypeYolo, Msg: yoloModeBannerMsg})
	default:
		return util.ReportInfo("Permission mode: " + permissionModeName(target))
	}
}

// setPermissionModeAndReport sets an exact permission mode from the command
// palette and announces where it landed, using the same banners as the
// toggle path.
func (m *UI) setPermissionModeAndReport(mode permission.PermissionMode) tea.Cmd {
	if m.sidebandPermissionPresetsActive() {
		// Local mode actions are merged into DSH presets when sideband
		// presets own policy; never emit a conflicting Sysadmin or local
		// mode banner.
		switch mode {
		case permission.PermissionModeYolo:
			return m.setSidebandYoloPresetAndReport(m.currentSessionID(), true, "input mode: code")
		case permission.PermissionModeSysadmin:
			return util.ReportInfo("Sysadmin mode is unified with the Full access permission preset.")
		default:
			if current, _, _, ok := m.sidebandPermissionCurrent(); ok &&
				strings.EqualFold(current, workspace.PermissionPresetDangerFullAccess) {
				return m.setSidebandYoloPresetAndReport(m.currentSessionID(), false, "input mode: code")
			}
			return util.ReportInfo("Permission mode: normal")
		}
	}
	if mode == permission.PermissionModeYolo && m.mode == uiInputModePlan {
		return m.switchPlanToYolo()
	}
	m.setPermissionMode(mode)
	switch mode {
	case permission.PermissionModeSysadmin:
		return util.CmdHandler(util.InfoMsg{Type: util.InfoTypeSysadmin, Msg: sysadminModeBannerMsg})
	case permission.PermissionModeYolo:
		return util.CmdHandler(util.InfoMsg{Type: util.InfoTypeYolo, Msg: yoloModeBannerMsg})
	default:
		return util.ReportInfo("Permission mode: " + permissionModeName(mode))
	}
}

// setEditorPrompt configures the textarea prompt function based on the current
// permission mode, or whether plan or bang mode is enabled.
func (m *UI) setEditorPrompt(mode permission.PermissionMode) {
	if m.bangMode {
		m.textarea.SetPromptFunc(4, m.bangPromptFunc)
		return
	}
	if m.mode == uiInputModePlan {
		m.textarea.SetPromptFunc(4, m.planPromptFunc)
		return
	}
	switch mode {
	case permission.PermissionModeSysadmin:
		m.textarea.SetPromptFunc(4, m.sysadminPromptFunc)
	case permission.PermissionModeYolo:
		m.textarea.SetPromptFunc(4, m.yoloPromptFunc)
	default:
		m.textarea.SetPromptFunc(4, m.normalPromptFunc)
	}
}

// normalPromptFunc returns the normal editor prompt style ("> " on the
// first line, "::: " on subsequent lines).
func (m *UI) normalPromptFunc(info textarea.PromptInfo) string {
	t := m.com.Styles
	if info.LineNumber == 0 {
		if info.Focused {
			return t.Editor.PromptNormalIconFocused.Render()
		}
		return "::: "
	}
	if info.Focused {
		return t.Editor.PromptNormalFocused.Render()
	}
	return t.Editor.PromptNormalBlurred.Render()
}

// planPromptFunc marks planning with a badge beside the editor.
func (m *UI) planPromptFunc(info textarea.PromptInfo) string {
	t := m.com.Styles
	if info.LineNumber == 0 {
		if info.Focused {
			return t.Editor.PromptPlanIconFocused.Render()
		}
		return t.Editor.PromptPlanIconBlurred.Render()
	}
	if info.Focused {
		return t.Editor.PromptPlanDotsFocused.Render()
	}
	return t.Editor.PromptPlanDotsBlurred.Render()
}

// yoloPromptFunc returns the yolo mode editor prompt style with warning icon
// and colored dots.
func (m *UI) yoloPromptFunc(info textarea.PromptInfo) string {
	t := m.com.Styles
	if info.LineNumber == 0 {
		if info.Focused {
			return t.Editor.PromptYoloIconFocused.Render()
		} else {
			return t.Editor.PromptYoloIconBlurred.Render()
		}
	}
	if info.Focused {
		return t.Editor.PromptYoloDotsFocused.Render()
	}
	return t.Editor.PromptYoloDotsBlurred.Render()
}

// bangPromptFunc returns the bang mode editor prompt style with Turtle-colored
// icon and dots.
func (m *UI) bangPromptFunc(info textarea.PromptInfo) string {
	t := m.com.Styles
	if info.LineNumber == 0 {
		if info.Focused {
			return t.Editor.PromptBangIconFocused.Render()
		}
		return t.Editor.PromptBangIconBlurred.Render()
	}
	if info.Focused {
		return t.Editor.PromptBangDotsFocused.Render()
	}
	return t.Editor.PromptBangDotsBlurred.Render()
}

// toggleInputMode advances the Shift+Tab cycle (code -> plan -> YOLO -> code),
// reading the position off the current state. Sysadmin is palette-only.
func (m *UI) toggleInputMode() tea.Cmd {
	if m.isAgentBusy() || m.modeSwitching {
		return util.ReportWarn("Agent is busy, please wait before switching input mode...")
	}
	m.syncSidebandPermissionPresentation()
	if host, ok := m.planModeHost(); ok {
		return m.toggleNativePlanMode(host)
	}
	if m.sidebandPermissionPresetsActive() {
		return m.toggleInputModeWithSidebandPresets()
	}
	if m.mode == uiInputModePlan {
		// Second step: plan -> YOLO coding. A permissive mode carried into
		// plan keeps its rung rather than being knocked down to plain YOLO.
		if !m.yoloActive() {
			m.setYolo(true)
		}
		return m.setInputMode(uiInputModeCode)
	}
	if m.yoloActive() {
		// Third step: YOLO, or a palette-chosen sysadmin, back to code.
		m.setYolo(false)
		return util.ReportInfo("input mode: code")
	}
	return m.setInputMode(uiInputModePlan)
}

// toggleInputModeWithSidebandPresets advances the Shift+Tab cycle when
// sideband permission presets own policy but no native DSH plan host is
// available. The YOLO rung toggles DSH danger-full-access through
// permissions.set rather than local PermissionSetMode/session/set_mode.
func (m *UI) toggleInputModeWithSidebandPresets() tea.Cmd {
	if m.mode == uiInputModePlan {
		// Leave local plan mode and land on the YOLO rung.
		cmds := []tea.Cmd{m.setInputMode(uiInputModeCode)}
		if !m.yoloActive() && !m.sidebandYoloEnabled() {
			cmds = append(cmds, m.setSidebandYoloPresetAndReport(m.currentSessionID(), true, "input mode: code"))
		}
		return tea.Batch(cmds...)
	}
	if m.yoloActive() || m.sidebandYoloEnabled() {
		return m.toggleSidebandYoloPresetAndReport(m.currentSessionID(), "input mode: code")
	}
	return m.setInputMode(uiInputModePlan)
}

// switchPlanToYolo handles activating YOLO while in plan mode: YOLO is a
// coding concern, so instead of a "plan + yolo" state the UI switches
// straight to the coder with YOLO enabled. Activation is idempotent — YOLO
// carried into plan mode stays on, and the user ends up in full YOLO mode
// either way.
func (m *UI) switchPlanToYolo() tea.Cmd {
	if m.isAgentBusy() || m.modeSwitching {
		return util.ReportWarn("Agent is busy, please wait before switching input mode...")
	}
	m.syncSidebandPermissionPresentation()
	if host, ok := m.planModeHost(); ok {
		sessionID := m.currentSessionID()
		if sessionID == "" {
			return util.ReportWarn("Open a session before switching input mode.")
		}
		return m.leaveNativePlanMode(host, sessionID)
	}
	if m.sidebandPermissionPresetsActive() {
		var cmds []tea.Cmd
		if m.mode == uiInputModePlan {
			cmds = append(cmds, m.setInputMode(uiInputModeCode))
		}
		if !m.yoloActive() && !m.sidebandYoloEnabled() {
			cmds = append(cmds, m.setSidebandYoloPresetAndReport(m.currentSessionID(), true, "Yolo mode disabled"))
		}
		if len(cmds) == 0 {
			return nil
		}
		return tea.Batch(cmds...)
	}
	// Idempotent by design: a sysadmin session carried into plan mode keeps
	// its mode rather than being knocked down to plain YOLO.
	if !m.yoloActive() {
		m.setYolo(true)
	}
	return m.setInputMode(uiInputModeCode)
}

// Mode banner copy shown in the status bar after switching modes.
const (
	planModeBannerMsg     = "Plan with Crush before generating any code."
	yoloModeBannerMsg     = "System level commands stay blocked. The rest run unprompted."
	sysadminModeBannerMsg = "All commands are unblocked. Use wisely."
)

func (m *UI) setInputMode(target uiInputMode) tea.Cmd {
	agentID := config.AgentPlan
	if target == uiInputModeCode {
		agentID = config.AgentCoder
	}

	// The permission mode is orthogonal to the input mode, so report it
	// alongside the mode instead of treating a YOLO-enabled coder as plain
	// "code".
	perm := permission.PermissionModeNormal
	if target == uiInputModeCode {
		perm = m.permModeCached()
	}

	// The agent switch is an HTTP round-trip in client/server mode, so it
	// runs off the update loop together with the model update. The mode and
	// editor prompt only change once the switch succeeds (applyModeSwitch),
	// so a failed switch never leaves the editor claiming a mode the
	// server's active agent does not match.
	m.modeSwitching = true
	return func() tea.Msg {
		err := m.com.Workspace.AgentSetMain(agentID)
		if err == nil {
			err = m.com.Workspace.UpdateAgentModel(context.Background())
		}
		return modeSwitchedMsg{
			mode: target,
			perm: perm,
			err:  err,
		}
	}
}

// applyModeSwitch finalizes an input-mode switch once the backend has
// settled. On error the previous mode is kept so the editor never claims a
// mode the server's active agent does not match.
func (m *UI) applyModeSwitch(msg modeSwitchedMsg) []tea.Cmd {
	if msg.err != nil {
		return []tea.Cmd{util.ReportError(msg.err)}
	}
	m.mode = msg.mode
	m.modeAdopted = false
	// Supersede any in-flight busy probe: it may have read the agent from
	// before this switch, and followMainAgent would then switch back.
	m.busyFetchGen++
	m.setEditorPrompt(m.permModeCached())
	var cmds []tea.Cmd
	if msg.continueSessionID != "" && m.session != nil && m.session.ID == msg.continueSessionID {
		cmds = append(cmds, m.sendMessageInternal("Implement the plan.", true))
	}
	switch {
	case msg.mode == uiInputModePlan:
		cmds = append(cmds, util.CmdHandler(util.InfoMsg{Type: util.InfoTypePlan, Msg: planModeBannerMsg}))
	case msg.perm == permission.PermissionModeSysadmin:
		cmds = append(cmds, util.CmdHandler(util.InfoMsg{Type: util.InfoTypeSysadmin, Msg: sysadminModeBannerMsg}))
	case msg.perm == permission.PermissionModeYolo:
		cmds = append(cmds, util.CmdHandler(util.InfoMsg{Type: util.InfoTypeYolo, Msg: yoloModeBannerMsg}))
	default:
		cmds = append(cmds, util.ReportInfo("input mode: code"))
	}
	return cmds
}

// modeSwitchedMsg reports that the async agent switch started by
// setInputMode has finished (successfully or not).
type modeSwitchedMsg struct {
	continueSessionID string
	mode              uiInputMode
	perm              permission.PermissionMode
	err               error
}

// followMainAgent adopts the input mode of the workspace's main agent and
// reports whether the mode changed. Every client of a server workspace
// shares that agent, so this is how a switch another client made shows
// here. It never switches the agent itself, and it leaves the mode alone
// while this client's own switch is in flight or when the agent is unknown,
// as with a server too old to report it.
func (m *UI) followMainAgent(agent string) bool {
	if m.modeSwitching {
		return false
	}
	mode := m.mode
	switch agent {
	case config.AgentCoder:
		mode = uiInputModeCode
	case config.AgentPlan:
		mode = uiInputModePlan
	}
	if mode == m.mode {
		return false
	}
	m.mode = mode
	m.modeAdopted = true
	return true
}

// sysadminPromptFunc returns the sysadmin mode editor prompt style with red
// warning icon and red dots.
func (m *UI) sysadminPromptFunc(info textarea.PromptInfo) string {
	t := m.com.Styles
	if info.LineNumber == 0 {
		if info.Focused {
			return t.Editor.PromptSysadminIconFocused.Render()
		} else {
			return t.Editor.PromptSysadminIconBlurred.Render()
		}
	}
	if info.Focused {
		return t.Editor.PromptSysadminDotsFocused.Render()
	}
	return t.Editor.PromptSysadminDotsBlurred.Render()
}

// closeCompletions closes the completions popup and resets state.
func (m *UI) closeCompletions() {
	m.completionsOpen = false
	m.completionsQuery = ""
	m.completionsStartIndex = 0
	m.completions.Close()
}

// completionsPosition returns the X and Y position for the completions popup.
func (m *UI) completionsPosition() image.Point {
	cur := m.textarea.Cursor()
	if cur == nil {
		return image.Point{
			X: m.layout.editor.Min.X,
			Y: m.layout.editor.Min.Y,
		}
	}
	return image.Point{
		X: cur.X + m.layout.editor.Min.X,
		Y: m.layout.editor.Min.Y + cur.Y + m.editorAttachmentsHeight() + m.bangWarningHeight(),
	}
}

// textareaWord returns the current word at the cursor position.
func (m *UI) textareaWord() string {
	return m.textarea.Word()
}

// isWhitespace returns true if the byte is a whitespace character.
func isWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// isAgentBusy returns true if the agent coordinator exists and is currently
// busy processing a request. It only reads the memoized state (it runs in
// per-message paths like the textarea placeholder, where a workspace probe
// would be an HTTP round-trip per keystroke in client/server mode); the
// value is refreshed off-thread, see workspace_cache.go.
func (m *UI) isAgentBusy() bool {
	if m.bangCancel != nil {
		return true
	}
	return m.agentBusyCache.val
}

// nextMessageNote tells the user a model change made mid-run skips the
// running turn.
func (m *UI) nextMessageNote() string {
	if m.isAgentBusy() {
		return " (applies to your next message)"
	}
	return ""
}

// hasSession returns true if there is an active session with a valid ID.
func (m *UI) hasSession() bool {
	return m.session != nil && m.session.ID != ""
}

// CurrentSession returns the active session, or nil when there is none.
// It is safe to call after the TUI has exited.
func (m *UI) CurrentSession() *session.Session {
	return m.session
}

// mimeOf detects the MIME type of the given content.
func mimeOf(content []byte) string {
	mimeBufferSize := min(512, len(content))
	return http.DetectContentType(content[:mimeBufferSize])
}

var readyPlaceholders = [...]string{
	"Ready!",
	"Ready...",
	"Ready?",
	"Ready for instructions",
}

var workingPlaceholders = [...]string{
	"Working!",
	"Working...",
	"Brrrrr...",
	"Prrrrrrrr...",
	"Processing...",
	"Thinking...",
}

// randomizePlaceholders selects random placeholder text for the textarea's
// ready and working states.
func (m *UI) randomizePlaceholders() {
	m.workingPlaceholder = workingPlaceholders[rand.Intn(len(workingPlaceholders))]
	m.readyPlaceholder = readyPlaceholders[rand.Intn(len(readyPlaceholders))]
}

// renderEditorView renders the compact image preview strip (when visible)
// above the textarea. Attachments of every other kind are represented only by
// their inline tokens in the composer text.
func (m *UI) renderEditorView(width int) string {
	strip := ""
	if m.attachments != nil {
		images := m.composerImagePreviewAttachments(m.textarea.Value())
		strip = m.attachments.RenderComposer(width, images)
	}
	lines := []string{strip}
	if strip != "" {
		// Explicit blank separator row between the strip and the textarea.
		lines = append(lines, "")
	}
	if warning := m.bangWarningView(width); warning != "" {
		lines = append(lines, warning)
	}
	textareaView := m.textarea.View()
	if len(m.composerTokens) > 0 {
		textareaView = m.styleComposerTokens(textareaView)
	}
	lines = append(lines, textareaView, "")
	return strings.Join(lines, "\n")
}

// bangWarningHeight reports the rows the bang risk strip occupies.
func (m *UI) bangWarningHeight() int {
	if m.bangRisk.Level == bang.RiskSafe || m.bangRisk.Reason == "" {
		return 0
	}
	return 1
}

// bangWarningView renders the one-line risk strip for bang mode, using
// the same warning chrome as status toasts. It returns "" when the
// current command is not flagged.
func (m *UI) bangWarningView(width int) string {
	if m.bangRisk.Level == bang.RiskSafe || m.bangRisk.Reason == "" {
		return ""
	}
	t := m.com.Styles
	tag := t.Status.WarnIndicator
	if m.bangRisk.Level == bang.RiskDangerous {
		tag = tag.SetString("DANGER")
	}
	line := tag.Render() + t.Status.WarnMessage.Render(m.bangRisk.Reason)
	return ansi.Truncate(line, width, "…")
}

// refreshBangRisk recomputes the advisory risk of the current bang-mode
// command. The verdict does not block execution; it only drives the
// warning strip. Recalculating on every update keeps the strip live as
// the user types, on history recall, and on paste, and clears it when
// bang mode ends.
func (m *UI) refreshBangRisk() {
	var next bang.Assessment
	if m.bangMode {
		next = bang.Assess(m.textarea.Value())
	}
	prev := m.bangRisk
	if next == prev {
		return
	}
	m.bangRisk = next
	m.invalidateFrames()
	// The strip adds a row to the editor, so the layout only needs to be
	// recomputed when it appears or disappears, not when the reason
	// changes.
	if (prev.Level == bang.RiskSafe) != (next.Level == bang.RiskSafe) &&
		m.status != nil && m.chat != nil {
		m.updateLayoutAndSize()
		if m.chat.Follow() {
			m.chat.ScrollToBottom()
		}
	}
}

// cacheSidebarLogo renders and caches the sidebar logo at the specified width.
func (m *UI) cacheSidebarLogo(width int) {
	m.sidebarLogo = renderLogo(m.com.Styles, true, width)
}

// applyTheme replaces the active styles with the given theme, drops the
// shared style caches, and refreshes every component that caches style
// data.
func (m *UI) applyTheme(s styles.Styles) {
	*m.com.Styles = s
	common.InvalidateStyleCaches()
	m.refreshStyles()
	m.chat.Restyle()
}

// previewTheme shows a theme from an open theme dialog, saving the theme in
// effect beforehand so closing the dialog can restore it.
func (m *UI) previewTheme(s styles.Styles) {
	if m.preThemeStyles == nil {
		saved := m.com.Styles.Clone()
		m.preThemeStyles = &saved
	}
	m.applyTheme(s)
}

// refreshStyles pushes the current *m.com.Styles into every subcomponent
// that copies or pre-renders style-dependent values at construction time.
// Callers are responsible for invalidating chat render caches.
func (m *UI) refreshStyles() {
	t := m.com.Styles
	m.header.refresh()
	if m.layout.sidebar.Dx() > 0 {
		m.cacheSidebarLogo(m.layout.sidebar.Dx())
	}
	m.textarea.SetStyles(t.Editor.Textarea)
	m.completions.SetStyles(t.Completions.Normal, t.Completions.Focused, t.Completions.Hovered, t.Completions.Match)
	m.completions.SetScrollbarStyles(t)
	m.attachments.SetStyles(t.Attachments)
	m.todoSpinner.Style = t.Pills.TodoSpinner
	m.status.help.Styles = t.Help
	m.dialog.RefreshStyles()
	if m.btwPanel != nil {
		m.btwPanel.RefreshStyles()
	}
	if r, ok := m.activeInline.(dialog.StyleRefresher); ok {
		r.RefreshStyles()
	}
}

// openThemeNewDialog opens the new theme naming dialog. The new theme
// inherits its palette from the currently active theme.
func (m *UI) openThemeNewDialog() {
	if m.dialog.ContainsDialog(dialog.ThemeNewID) {
		m.dialog.BringToFront(dialog.ThemeNewID)
		return
	}
	base := common.ThemeNameFromConfig(m.com.Config())
	m.dialog.OpenDialog(dialog.NewThemeNew(m.com, base))
}

// openThemeDialog opens the theme picker dialog.
func (m *UI) openThemeDialog() {
	if m.dialog.ContainsDialog(dialog.ThemeID) {
		m.dialog.BringToFront(dialog.ThemeID)
		return
	}
	themeDialog := dialog.NewTheme(m.com)
	m.dialog.OpenDialog(themeDialog)
}

// openThemeEditorDialog opens the theme editor dialog for the given theme.
// An empty themeName edits the currently active theme.
func (m *UI) openThemeEditorDialog(themeName string) {
	if m.dialog.ContainsDialog(dialog.ThemeEditorID) {
		m.dialog.BringToFront(dialog.ThemeEditorID)
		return
	}
	themeDialog := dialog.NewThemeEditor(m.com, themeName)
	m.dialog.OpenDialog(themeDialog)
}

// sendMessage sends a message with the given content and attachments.
func (m *UI) sendMessage(content string, attachments ...message.Attachment) tea.Cmd {
	return m.sendMessageInternal(content, false, attachments...)
}

// sendMessageInternal can hide a generated continuation from the chat.
func (m *UI) sendMessageInternal(content string, hidden bool, attachments ...message.Attachment) tea.Cmd {
	m.chat.ClearMessageFocus()
	if err := m.com.Workspace.AgentReadyErr(); err != nil {
		return util.ReportError(err)
	}

	// Any new prompt supersedes a pending, unconfirmed plan and any retry
	// offered for the previous failed turn.
	m.setPlanReadyPending("")
	m.turnOutcome = ""
	m.turnRetry = nil

	var cmds []tea.Cmd
	if !m.hasSession() {
		if m.creatingSession {
			return util.ReportInfo("Creating session, please wait…")
		}
		action := &pendingSessionAction{
			kind:        sessionActionPrompt,
			prompt:      content,
			hidden:      hidden,
			attachments: append([]message.Attachment(nil), attachments...),
		}
		return m.startSessionCreation(action)
	}

	// Hidden continuations are not user prompts; do not pollute recall
	// with them.
	if !hidden {
		m.clearAutoRecapOnActivity(m.currentSessionID())
		if cmd := m.recordPrompt(content); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}

	// A queued prompt belongs in the queue pill and keeps the running
	// turn's spinner and clock. A fresh turn gets its own, from now.
	sessionID := m.currentSessionID()
	queued := m.turnInFlight(sessionID)
	// Loading an idle session freezes ghost spinners; sending unfreezes.
	m.animClock.frozen = false
	if !queued {
		common.StartTurn(sessionID)
		echo := content
		echoAttachments := attachments
		if hidden {
			echo, echoAttachments = "", nil
		}
		if m.showPendingTurn(sessionID, echo, echoAttachments) {
			m.chat.ScrollToBottom()
		}
	}

	// sessionID is captured above, before the commands below run, so it
	// cannot race the main goroutine updating m.session.
	// Optimistically mark the agent busy: the prompt we are about to submit
	// either starts a run or is enqueued behind one. This keeps esc pressed
	// right after enter routing to cancelAgent instead of reading a stale
	// idle value; the authoritative state arrives via agentRunSubmittedMsg.
	// Bump the busy/queue generations so any probe started before this
	// optimistic write is discarded rather than reverting us to idle.
	m.agentBusyCache.set(true)
	m.busyFetchGen++
	m.invalidatePromptQueue()
	// A prompt sent behind a busy turn shows in the queue pill right away
	// rather than once the agent has built its run and enqueued it. Hidden
	// prompts never show, matching the server's list.
	var pendingID uint64
	if queued && !hidden && !m.nativeQueueActive {
		pendingID = m.promptQueue.Add(content)
		m.updateLayoutAndSize()
	}
	if m.lastSent == nil {
		m.lastSent = make(map[string]*pendingSessionAction)
	}
	m.lastSent[sessionID] = &pendingSessionAction{
		kind:        sessionActionPrompt,
		prompt:      content,
		hidden:      hidden,
		attachments: append([]message.Attachment(nil), attachments...),
		sessionID:   sessionID,
	}
	ws := m.com.Workspace
	queuedSubmission := queued
	cmds = append(cmds, func() tea.Msg {
		// AgentRun is fire-and-forget: it returns once the prompt has
		// been accepted (HTTP 202) or synchronously with a validation
		// or transport error. Run failures and cancellation surface
		// through SSE-derived events, not this return value.
		runCtx := context.Background()
		if hidden {
			runCtx = message.WithHiddenUserMessage(runCtx)
		}
		err := ws.AgentRun(runCtx, sessionID, content, attachments...)
		return agentRunSubmittedMsg{sessionID: sessionID, pendingID: pendingID, queued: queuedSubmission, err: err}
	})
	return tea.Batch(cmds...)
}

// runShellCommand executes a shell command locally, without triggering the
// LLM. The result is displayed as a tool-style item in the chat, and for the
// ACP workspace it never reaches the agent.
func (m *UI) runShellCommand(command string) tea.Cmd {
	var cmds []tea.Cmd
	if !m.hasSession() {
		action := &pendingSessionAction{kind: sessionActionShell, prompt: command}
		return m.startSessionCreation(action)
	}

	sessionID := m.session.ID
	contentWidth := min(m.layout.main.Dx()-2, 120)

	// Bang commands are recalled with their prefix, next to regular prompts.
	if cmd := m.recordPrompt("!" + command); cmd != nil {
		cmds = append(cmds, cmd)
	}

	if m.liveBangRuns == nil {
		m.liveBangRuns = make(map[bangRun]int)
	}
	m.liveBangRuns[bangRun{sessionID, command}]++

	// Append a pending shell item immediately so the user sees feedback.
	pendingItem := chat.NewPendingShellItem(m.com.Styles, command)
	// Bang mode runs without the agent, so re-enable the animation clock
	// that a non-busy session reload may have frozen.
	m.animClock.frozen = false
	m.chat.AppendMessages(pendingItem)
	m.chat.ScrollToBottom()

	// Stream output via channel. The progress callback writes chunks
	// to streamCh; a reader cmd converts them to shellStreamMsg values.
	streamCh := make(chan string, 64)
	pendingID := pendingItem.ID()

	onProgress := func(chunk string) {
		select {
		case streamCh <- chunk:
		default:
			// Drop if UI can't keep up.
		}
	}

	// Reader cmd: drains streamCh into shellStreamMsg until closed.
	cmds = append(cmds, func() tea.Msg {
		chunk, ok := <-streamCh
		if !ok {
			return nil
		}
		return shellStreamMsg{PendingID: pendingID, Chunk: chunk, streamCh: streamCh}
	})

	ctx, cancel := context.WithCancel(context.Background())
	m.bangCancel = cancel
	m.turnOutcome = ""

	cmds = append(cmds, func() tea.Msg {
		resp, err := m.com.Workspace.AgentRunShellCommand(ctx, sessionID, command, contentWidth, onProgress)
		close(streamCh)
		switch {
		case errors.Is(err, context.Canceled):
			// Keep cancellation distinct from success; the item renders the
			// conventional SIGINT exit code and stops spinning.
			return shellResultMsg{
				PendingID: pendingID,
				Command:   command,
				Output:    resp.Output,
				ExitCode:  130,
			}
		case err != nil:
			// Finish the pending shell card with the error text so it never
			// stays spinning forever.
			output := resp.Output
			if output != "" && !strings.HasSuffix(output, "\n") {
				output += "\n"
			}
			output += fmt.Sprintf("shell: %v", err)
			return shellResultMsg{
				PendingID: pendingID,
				Command:   command,
				Output:    output,
				ExitCode:  1,
			}
		default:
			return shellResultMsg{
				PendingID: pendingID,
				Command:   command,
				Output:    resp.Output,
				ExitCode:  resp.ExitCode,
			}
		}
	})
	return tea.Batch(cmds...)
}

const cancelTimerDuration = 2 * time.Second

// cancelTimerCmd creates a command that expires the cancel timer.
func cancelTimerCmd() tea.Cmd {
	return tea.Tick(cancelTimerDuration, func(time.Time) tea.Msg {
		return cancelTimerExpiredMsg{}
	})
}

// cancelAgent handles the cancel key press. The first press sets isCanceling to true
// and starts a timer. The second press (before the timer expires) actually
// cancels the agent.
func (m *UI) cancelAgent() tea.Cmd {
	if !m.hasSession() {
		return nil
	}

	// Gate on the memoized ready state: esc is a hot key and AgentIsReady
	// is a synchronous HTTP round-trip in client/server mode.
	if !m.agentReady {
		return nil
	}

	if m.isCanceling {
		// Second escape press — actually cancel.
		return m.cancelActiveTurn()
	}

	// Queued prompts pending: esc clears the queue, decided from the cached
	// queue rather than a synchronous workspace probe. When the native queue
	// is active, only native items count: an empty native queue never falls
	// through to clearing the client fallback queue.
	if m.nativeQueueActive {
		if len(m.nativeQueue) > 0 {
			return m.clearNativeQueueCmd()
		}
	} else if m.queueCount() > 0 {
		return m.clearLegacyQueueNow()
	}

	// First escape press - set canceling state and start timer.
	m.isCanceling = true
	return cancelTimerCmd()
}

// cancelActiveTurn performs the actual cancel request for the running
// session. It is shared by the double-Esc path and the stalled-turn Stop
// button.
func (m *UI) cancelActiveTurn() tea.Cmd {
	if !m.hasSession() || !m.agentReady {
		return nil
	}
	m.isCanceling = false

	// Cancel a running bang command if one is in progress.
	if m.bangCancel != nil {
		m.bangCancel()
		m.bangCancel = nil
	}

	m.com.Workspace.AgentCancel(m.session.ID)
	// Stop the spinning todo indicator and drop the memoized busy state
	// the cancel just changed; the pill re-renders now from last-known
	// state and again when the off-thread refresh (and the agent's own
	// events) land.
	m.todoIsSpinning = false
	m.invalidateBusyCaches()
	m.renderPills()
	return m.dispatchBusyRefresh()
}

// openDialog opens a dialog by its ID.
func (m *UI) openDialog(id string) tea.Cmd {
	var cmds []tea.Cmd
	switch id {
	case dialog.SessionsID:
		if cmd := m.openSessionsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ModelsID:
		if cmd := m.openModelsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.AuthID:
		m.openAuthDialog()
	case dialog.HelpID:
		if cmd := m.openHelpDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.CommandsID:
		if cmd := m.openCommandsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.NotificationsID:
		if cmd := m.openNotificationsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.MCPConfigID:
		if cmd := m.openMCPConfigDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.GoalID:
		if cmd := m.openGoalDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.PermissionModeID:
		m.openPermissionModeDialog()
	case dialog.FilePickerID:
		if cmd := m.openFilesDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ThemeID:
		m.openThemeDialog()
	case dialog.ThemeNewID:
		m.openThemeNewDialog()
	case dialog.ThemeEditorID:
		m.openThemeEditorDialog("")
	case dialog.QuitID:
		if cmd := m.openQuitDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	default:
		// Unknown dialog
		break
	}
	return tea.Batch(cmds...)
}

// openPermissionModeDialog opens the picker for the session's permission
// mode or sideband permission presets.
func (m *UI) openPermissionModeDialog() {
	if m.dialog.ContainsDialog(dialog.PermissionModeID) {
		m.dialog.BringToFront(dialog.PermissionModeID)
		return
	}
	m.dialog.OpenDialog(dialog.NewPermissionMode(m.com, m.currentSessionID()))
}

// openQuitDialog opens the quit confirmation dialog.
func (m *UI) openQuitDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.QuitID) {
		// Bring to front
		m.dialog.BringToFront(dialog.QuitID)
		return nil
	}

	quitDialog := dialog.NewQuit(m.com)
	m.dialog.OpenDialog(quitDialog)
	return nil
}

// openModelsDialog opens the picker for the model option the agent
// advertised. A model is a session property: the options arrive in
// session/new, so before the first conversation there is no session to read
// them from. Rather than sending the user away with a warning, the picker
// starts the session the conversation would have started anyway.
func (m *UI) openModelsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.ModelsID) {
		// Bring to front
		m.dialog.BringToFront(dialog.ModelsID)
		return nil
	}

	host, ok := m.com.Workspace.(workspace.ConfigHost)
	if !ok {
		return util.ReportWarn("The connected agent does not support choosing a model.")
	}
	option, ok := modelConfigOption(host.ConfigOptions())
	if !ok {
		if m.hasSession() {
			return util.ReportWarn("The connected agent does not advertise a model.")
		}
		// The options only exist after session/new. Create the session
		// off-thread first and reopen the picker once it exists.
		return m.startSessionCreation(&pendingSessionAction{kind: sessionActionOpenModels})
	}

	m.dialog.OpenDialog(dialog.NewModels(m.com, option))
	return nil
}

// openReasoningEffortDialog opens the picker for the agent's reasoning-effort
// option. Like the model picker, a session must exist before the agent
// advertises it, so opening it early creates the session the first prompt
// would have created.
func (m *UI) openReasoningEffortDialog() tea.Cmd {
	host, ok := m.com.Workspace.(workspace.ConfigHost)
	if !ok {
		return util.ReportWarn("The connected agent does not support choosing reasoning effort.")
	}
	option, ok := effortConfigOption(host.ConfigOptions())
	if !ok {
		if m.hasSession() {
			return util.ReportWarn("The connected agent does not advertise reasoning effort.")
		}
		return m.startSessionCreation(&pendingSessionAction{kind: sessionActionOpenReasoning})
	}
	if id := dialog.ConfigOptionDialogID(option.ID); m.dialog.ContainsDialog(id) {
		m.dialog.BringToFront(id)
		return nil
	}
	m.dialog.OpenDialog(dialog.NewConfigOption(m.com, option))
	return nil
}

// effortConfigOption finds the agent's reasoning-effort option by its
// common protocol ID or its semantic category.
func effortConfigOption(options []workspace.ConfigOption) (workspace.ConfigOption, bool) {
	for _, option := range options {
		if option.Boolean {
			continue
		}
		if option.ID == "reasoning_effort" || option.Category == "thought_level" {
			return option, true
		}
	}
	return workspace.ConfigOption{}, false
}

// modelConfigOption returns the option the model picker should show: the
// agent's model-category option, the option named "model", or the first
// select option it advertised.
func modelConfigOption(options []workspace.ConfigOption) (workspace.ConfigOption, bool) {
	var fallback *workspace.ConfigOption
	for i := range options {
		option := options[i]
		if option.Boolean {
			continue
		}
		if option.Category == "model" || option.ID == "model" {
			return option, true
		}
		if fallback == nil {
			fallback = &options[i]
		}
	}
	if fallback != nil {
		return *fallback, true
	}
	return workspace.ConfigOption{}, false
}

// refreshAgentCommands mirrors a changed agent command list into an open
// command palette. The palette reads the capability itself when it opens, so
// this only matters for a palette that is already on screen.
func (m *UI) refreshAgentCommands(sessionID string) {
	if m.session == nil || sessionID != m.session.ID {
		return
	}
	dia := m.dialog.Dialog(dialog.CommandsID)
	if dia == nil {
		return
	}
	palette, ok := dia.(*dialog.Commands)
	if !ok {
		return
	}
	host, ok := m.com.Workspace.(workspace.CommandHost)
	if !ok {
		return
	}
	palette.SetAgentCommands(host.Commands(sessionID))
}

// openCommandsDialog opens the commands dialog.
func (m *UI) openCommandsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.CommandsID) {
		// Bring to front
		m.dialog.BringToFront(dialog.CommandsID)
		return nil
	}

	var sessionID string
	hasSession := m.session != nil
	if hasSession {
		sessionID = m.session.ID
	}
	hasTodos := hasSession && hasIncompleteTodos(m.session.Todos)
	hasQueue := m.queueCount() > 0

	commands, err := dialog.NewCommands(m.com, sessionID, hasSession, hasTodos, hasQueue, m.isTransparent, m.customCommands)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(commands)

	return commands.InitialCmd()
}

// openNotificationsDialog opens the notification style picker dialog.
func (m *UI) openNotificationsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.NotificationsID) {
		m.dialog.BringToFront(dialog.NotificationsID)
		return nil
	}

	notificationsDialog := dialog.NewNotifications(m.com)
	m.dialog.OpenDialog(notificationsDialog)
	return nil
}

// applySessionDialogEvent keeps an already-open sessions dialog current with
// session pubsub events, avoiding a re-list per event.
func (m *UI) applySessionDialogEvent(msg pubsub.Event[session.Session]) {
	if m.dialog == nil {
		return
	}
	d, ok := m.dialog.Dialog(dialog.SessionsID).(*dialog.Session)
	if !ok || d == nil {
		return
	}
	if msg.Type == pubsub.DeletedEvent {
		d.ApplySessionDelete(msg.Payload.ID)
		return
	}
	d.ApplySessionUpdate(msg.Payload)
}

// openSessionsDialog opens the sessions dialog. If the dialog is already open,
// it brings it to the front. Otherwise, it will list all the sessions and open
// the dialog.
func (m *UI) openSessionsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.SessionsID) {
		// Bring to front
		m.dialog.BringToFront(dialog.SessionsID)
		return nil
	}

	selectedSessionID := ""
	if m.session != nil {
		selectedSessionID = m.session.ID
	}

	dialog, err := dialog.NewSessions(m.com, selectedSessionID)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(dialog)
	return nil
}

// openFilesDialog opens the file picker dialog.
func (m *UI) openFilesDialog() tea.Cmd {
	if !m.currentModelSupportsImages() {
		return util.ReportWarn("The current model does not support image attachments")
	}
	if m.dialog.ContainsDialog(dialog.FilePickerID) {
		// Bring to front
		m.dialog.BringToFront(dialog.FilePickerID)
		return nil
	}

	filePicker, cmd := dialog.NewFilePicker(m.com)
	filePicker.SetImageCapabilities(&m.caps)
	m.dialog.OpenDialog(filePicker)

	return cmd
}

// openPermissionsDialog opens the permissions dialog for a permission request,
// or queues it behind the one already showing instead of replacing it.
func (m *UI) openPermissionsDialog(perm permission.PermissionRequest) tea.Cmd {
	// CRUSH_PERMISSIONS_PIPED=1: another client (an editor Crush runs in)
	// shows the prompts and answers them, so this UI doesn't ask twice.
	if piped, _ := strconv.ParseBool(os.Getenv("CRUSH_PERMISSIONS_PIPED")); piped {
		return nil
	}
	if m.hasPermissionRequest(perm) {
		return nil
	}
	if d, ok := m.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions); ok && d != nil {
		m.permissionQueue = append(m.permissionQueue, perm)
		return util.ReportInfo(fmt.Sprintf("Permission request queued (%d waiting)", len(m.permissionQueue)))
	}
	return m.showPermissionsDialog(perm)
}

// showPermissionsDialog opens the modal for perm.
func (m *UI) showPermissionsDialog(perm permission.PermissionRequest) tea.Cmd {
	// Get diff mode from config.
	var opts []dialog.PermissionsOption
	if cfg := m.com.Config(); cfg != nil && cfg.Options != nil && cfg.Options.TUI != nil {
		if diffMode := cfg.Options.TUI.DiffMode; diffMode != "" {
			opts = append(opts, dialog.WithDiffMode(diffMode == "split"))
		}
	}

	permDialog := dialog.NewPermissions(m.com, perm, opts...)
	m.dialog.OpenDialogWithGrace(permDialog)
	return nil
}

// permissionKey identifies a permission request for dedupe and matching.
func permissionKey(perm permission.PermissionRequest) string {
	if perm.ID != "" {
		return perm.ID
	}
	return perm.ToolCallID
}

// hasPermissionRequest reports whether perm is already the active modal or
// waiting in the queue.
func (m *UI) hasPermissionRequest(perm permission.PermissionRequest) bool {
	if d, ok := m.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions); ok && d != nil {
		if d.RequestID() == perm.ID && perm.ID != "" {
			return true
		}
		if perm.ID == "" && d.ToolCallID() == perm.ToolCallID {
			return true
		}
	}
	key := permissionKey(perm)
	if key == "" {
		return false
	}
	for _, queued := range m.permissionQueue {
		if permissionKey(queued) == key {
			return true
		}
	}
	return false
}

// showNextQueuedPermission opens the oldest queued permission request, if any.
func (m *UI) showNextQueuedPermission() tea.Cmd {
	if len(m.permissionQueue) == 0 {
		return nil
	}
	next := m.permissionQueue[0]
	m.permissionQueue = m.permissionQueue[1:]
	return m.showPermissionsDialog(next)
}

// dropQueuedPermission removes a resolved request from the queue.
func (m *UI) dropQueuedPermission(notification permission.PermissionNotification) {
	if len(m.permissionQueue) == 0 {
		return
	}
	m.permissionQueue = slices.DeleteFunc(m.permissionQueue, func(perm permission.PermissionRequest) bool {
		if notification.ToolCallID != "" {
			return perm.ToolCallID == notification.ToolCallID
		}
		return false
	})
}

// permissionToolName returns a readable tool name for a pending request, for
// timeout notices.
func (m *UI) permissionToolName(toolCallID string) string {
	if d, ok := m.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions); ok && d != nil && d.ToolCallID() == toolCallID {
		if name := d.ToolName(); name != "" {
			return name
		}
	}
	for _, perm := range m.permissionQueue {
		if perm.ToolCallID == toolCallID && perm.ToolName != "" {
			return perm.ToolName
		}
	}
	return ""
}

// openBatchFormDialog activates a tabbed multi-question form in
// the editor area. Single questions render without tabs or confirm.
// It reports whether it opened a form, which it doesn't for a batch
// the open form already shows.
func (m *UI) openBatchFormDialog(batch question.Request) bool {
	// Close any existing question form first to prevent stacking.
	if qf, ok := m.activeInline.(*dialog.QuestionForm); ok && qf != nil {
		// The server re-sends a pending batch whenever a client reports
		// its session; keep the form already showing it so the answers
		// typed so far survive.
		if qf.BatchID == batch.ID {
			return false
		}
		m.activeInline = nil
	}

	form := dialog.NewQuestionForm(m.com.Styles, batch)
	form.OnAnswer = func(responses []question.Answer) {
		m.com.Workspace.QuestionAnswer(batch.ID, responses)
	}
	form.OnCancel = func() {
		m.com.Workspace.QuestionCancel(batch.ID)
	}
	form.OnDecline = func() {
		m.com.Workspace.QuestionDecline(batch.ID)
	}
	m.activeInline = form
	m.textarea.Blur()
	m.focus = uiFocusEditor
	m.activeInline.SetFocused(true)
	m.updateLayoutAndSize()
	return true
}

// handleQuestionNotification dismisses an open question form when
// the batch it shows has been resolved. Notifications for other
// concurrent batches leave the active form alone.
func (m *UI) handleQuestionNotification(notification question.Notification) {
	qf, ok := m.activeInline.(*dialog.QuestionForm)
	if !ok || qf == nil {
		return
	}
	if notification.BatchID != "" && qf.BatchID != "" && notification.BatchID != qf.BatchID {
		return
	}
	m.activeInline = nil
	m.textarea.Focus()
	m.updateLayoutAndSize()
}

// editorAttachmentsHeight returns the rows above the textarea reserved by
// the composer: always one blank separator row, plus the compact image strip
// (3 rows) when it is visible.
func (m *UI) editorAttachmentsHeight() int {
	if m.attachments == nil {
		return 1
	}
	images := m.composerImagePreviewAttachments(m.textarea.Value())
	if h := m.attachments.ComposerHeight(m.editorContentWidth(), images); h > 0 {
		return h + 1
	}
	return 1
}

// editorContentWidth returns the content width available to the
// editor area for the current state. It depends only on terminal
// width and layout (not on editor height), so it can be computed
// before the editor's height is known. This is the single source
// of truth for the inline editor width used by both layout sizing
// and Height() queries.
func (m *UI) editorContentWidth() int {
	width := m.width - 2 // appRect horizontal margins
	if m.state == uiChat && !m.isCompact {
		width -= 30 // sidebar column
	}
	return width
}

// collapsedInlineEditor returns the active inline editor when it should use
// its compact representation while chat has focus.
func (m *UI) collapsedInlineEditor() (dialog.CollapsibleInlineEditor, bool) {
	if m.focus == uiFocusEditor {
		return nil, false
	}
	collapsible, ok := m.activeInline.(dialog.CollapsibleInlineEditor)
	if !ok || !collapsible.ShouldCollapse(m.editorContentWidth(), m.height) {
		return nil, false
	}
	return collapsible, true
}

// handlePermissionNotification updates tool items when permission state changes
// and advances the dialog queue on a final resolution.
func (m *UI) handlePermissionNotification(notification permission.PermissionNotification) tea.Cmd {
	if notification.Granted || notification.Denied || notification.Cancelled {
		m.resolvePermissionAttention(notification)
		m.forgetApprovalMetadata(notification.ToolCallID)
	}
	if m.chat != nil {
		if toolItem := m.chat.MessageItem(notification.ToolCallID); toolItem != nil {
			if permItem, ok := toolItem.(chat.ToolMessageItem); ok {
				switch {
				case notification.Granted:
					permItem.SetStatus(chat.ToolStatusRunning)
				case notification.Cancelled:
					permItem.SetStatus(chat.ToolStatusCanceled)
				case notification.Denied:
					permItem.SetStatus(chat.ToolStatusError)
				}
			}
		}
	}

	if !notification.Granted && !notification.Denied && !notification.Cancelled {
		return nil
	}

	var cmds []tea.Cmd
	if notification.TimedOut && notification.Denied && !notification.Granted {
		msg := "Permission request timed out and was denied."
		if name := m.permissionToolName(notification.ToolCallID); name != "" {
			msg = fmt.Sprintf("Permission request for %s timed out and was denied.", name)
		}
		cmds = append(cmds, util.ReportWarn(msg))
	}

	// Remove the request from the queue and, if it is the active modal,
	// close it and show the next queued request.
	m.dropQueuedPermission(notification)
	if d := m.dialog.Dialog(dialog.PermissionsID); d != nil {
		if perm, ok := d.(*dialog.Permissions); ok && perm.ToolCallID() == notification.ToolCallID {
			m.dialog.CloseDialog(dialog.PermissionsID)
			if cmd := m.showNextQueuedPermission(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}
	return tea.Batch(cmds...)
}

// handlePlanHandoff checks whether a completed run in plan mode contained the
// plan-ready sentinel marker and, if so, opens the plan handoff dialog.
func (m *UI) handlePlanHandoff(rc workspace.RunComplete) tea.Cmd {
	if m.mode != uiInputModePlan {
		return nil
	}
	if m.nativePlanModeOwnsPlan() {
		// DSH native plan mode presents plans through exit_plan_mode and the
		// user-questions review flow; never double-handle the local sentinel.
		slog.Debug("Skipping local plan handoff in native DSH plan mode", "session_id", rc.SessionID)
		return nil
	}
	if rc.Error != "" || rc.Cancelled {
		return nil
	}
	if m.session == nil || rc.SessionID != m.session.ID {
		return nil
	}
	if !common.PlanReadyMarkerPresent(rc.Text) {
		slog.Debug("Plan run completed without ready marker", "session_id", rc.SessionID)
		return nil
	}
	m.setPlanReadyPending(rc.SessionID)
	if _, ok := m.activeInline.(*dialog.PlanHandoffInline); ok {
		return nil
	}
	m.openPlanHandoff()
	return nil
}

// resetPlanModeState drops any pending plan handoff and, when plan mode is
// active, switches back to code mode. Used when the UI moves to a different
// session, since plan mode is scoped to the session it was enabled in. Plan
// mode followed from another client is kept: the agent is shared, so
// switching it back would end planning in the client that enabled it.
func (m *UI) resetPlanModeState() tea.Cmd {
	m.setPlanReadyPending("")
	if _, ok := m.activeInline.(*dialog.PlanHandoffInline); ok {
		m.activeInline = nil
		m.textarea.Focus()
	}
	if m.mode != uiInputModePlan || m.modeAdopted {
		return nil
	}
	if _, ok := m.planModeHost(); ok || m.nativePlanKnown {
		// DSH native plan mode is session-scoped durable state. Switching
		// sessions only drops this client's UI badge; it must not call
		// plan.set false for the session being left.
		m.mode = uiInputModeCode
		m.modeAdopted = false
		m.clearNativePlanState(false)
		m.setEditorPrompt(m.permModeCached())
		m.invalidateFrames()
		return nil
	}
	// The backend rejects agent switches while a run is active (409). When
	// one is, keep the mode as-is: the server's active agent still matches
	// what the editor shows, and the next Shift+Tab lands back in code mode
	// once the run finishes.
	if m.isAgentBusy() {
		return nil
	}
	return m.setInputMode(uiInputModeCode)
}

// setPlanReadyPending records (or clears, with an empty ID) the session that
// has an unconfirmed ready plan.
func (m *UI) setPlanReadyPending(sessionID string) {
	m.planReadySessionID = sessionID
}

// openPlanHandoff replaces the textarea with the inline "switch to code"
// prompt. Dismissing it keeps the pending plan, so the prompt can be reopened
// by pressing enter on an empty editor while still in plan mode.
func (m *UI) openPlanHandoff() {
	inline := dialog.NewPlanHandoffInline(m.com)
	inline.OnConfirm = func(yolo bool) tea.Cmd {
		// The handoff asks a yes/no question about YOLO, so answer it
		// literally: declining drops the session back to normal.
		if m.yoloActive() != yolo {
			m.setYolo(yolo)
		}
		m.setPlanReadyPending("")
		sessionID := m.session.ID
		cmd := m.setInputMode(uiInputModeCode)
		return func() tea.Msg {
			result := cmd()
			if switched, ok := result.(modeSwitchedMsg); ok {
				switched.continueSessionID = sessionID
				return switched
			}
			return result
		}
	}
	inline.OnRequestChanges = func(feedback string) tea.Cmd {
		return m.sendMessage(feedback)
	}
	m.activeInline = inline
	m.textarea.Blur()
	m.focus = uiFocusEditor
	m.activeInline.SetFocused(true)
	if m.status != nil {
		m.updateLayoutAndSize()
	}
}

// forkSession asks the workspace to create a new session from the current
// one. The command stays visible in the palette even when the agent does not
// advertise ACP's unstable session/fork capability; in that case this reports
// a warning instead of doing nothing, so the reason is discoverable.
func (m *UI) forkSession() tea.Cmd {
	if !m.hasSession() {
		return util.ReportWarn("No active session to fork.")
	}
	// SessionForkHost owns the capability decision: the ACP workspace says
	// yes when either the sideband session-cut feature (mode fork-session)
	// or ACP's unstable session/fork is available. The UI must not gate on
	// the ACP strategy table first, or it would hide sideband whole-session
	// forks from agents that do not advertise session/fork.
	host, ok := m.com.Workspace.(workspace.SessionForkHost)
	if !ok {
		return util.ReportWarn("This workspace does not support forking sessions.")
	}
	if !host.CanForkSession() {
		return util.ReportWarn("The connected agent does not support forking sessions (neither sideband session-cut nor session/fork is available).")
	}
	sessionID := m.session.ID
	return func() tea.Msg {
		forked, err := host.ForkSession(context.Background(), sessionID)
		if err != nil {
			return forkSessionMsg{err: err}
		}
		return forkSessionMsg{session: &forked}
	}
}

// newSession clears the current session state and prepares for a new session.
// The actual session creation happens when the user sends their first message.
// Returns a command to reload prompt history.
func (m *UI) newSession() tea.Cmd {
	if !m.hasSession() {
		return nil
	}

	planCmd := m.resetPlanModeState()
	sideCmd := m.resetSideQuestionForSessionSwitch()
	m.resetRecapForSessionSwitch()
	m.turnOutcome = ""
	m.session = nil
	m.sidebarOffset = 0
	m.sessionFiles = nil
	m.sessionSubagents = nil
	m.sessionJobs = nil
	m.sessionGoal = nil
	m.sessionFileReads = nil
	m.sidebarHoverJob = 0
	m.sidebarHoverGoal = false
	if m.dialog != nil {
		m.dialog.CloseDialog(dialog.JobOutputID)
		m.dialog.CloseDialog(dialog.GoalID)
	}
	m.setState(uiLanding, uiFocusEditor)
	m.textarea.Focus()
	m.chat.Blur()
	m.chat.ClearMessages()
	m.pillsExpanded = false
	m.pillsAutoExpanded = false
	m.promptQueue.Reset()
	m.promptQueueCheckedAt = time.Now()
	m.nativeQueue = nil
	m.nativeQueueActive = false
	m.queueSelected = 0
	m.queueHoverRow = 0
	m.invalidateBusyCaches()
	m.invalidatePromptQueue()
	m.loadGen++
	m.loadingSession = false
	m.loadingSessionID = ""
	m.sessionLoadErr = nil
	m.sessionLoadErrID = ""
	m.clearPendingRewindPrompt()
	m.turnRetry = nil
	m.clearTurnStalled("")
	m.pillsView = ""
	m.historyReset()
	return tea.Batch(
		planCmd,
		sideCmd,
		m.reportCurrentSession(""),
	)
}

// checkBangModeAfterPaste engages bang mode when pasted text starts with
// optional whitespace followed by "!". It strips the prefix and adjusts
// the cursor, mirroring the keypress bang-mode entry logic.
func (m *UI) checkBangModeAfterPaste() {
	if m.bangMode {
		return
	}
	val := m.textarea.Value()
	trimmed := strings.TrimLeftFunc(val, unicode.IsSpace)
	if !strings.HasPrefix(trimmed, "!") {
		return
	}
	m.bangMode = true
	m.bangWasEmpty = true
	stripped := trimmed[1:]
	m.textarea.SetValue(stripped)
	col := m.textarea.Column()
	m.textarea.SetCursorColumn(max(0, col-(len(val)-len(stripped))))
	m.setEditorPrompt(m.permModeCached())
}

// handlePasteMsg handles a paste message.
func (m *UI) handlePasteMsg(msg tea.PasteMsg) tea.Cmd {
	// Normalize \r\n before the textarea sanitizer sees it.
	msg.Content = strings.ReplaceAll(msg.Content, "\r\n", "\n")

	if m.dialog.HasDialogs() {
		return m.handleDialogMsg(msg)
	}

	if m.focus != uiFocusEditor {
		return nil
	}

	if hasPasteExceededThreshold(msg) {
		return func() tea.Msg {
			content := []byte(msg.Content)
			if int64(len(content)) > common.MaxAttachmentSize {
				return util.ReportWarn("Paste is too big (>5mb)")
			}
			name := fmt.Sprintf("paste_%d.txt", m.pasteIdx())
			mimeBufferSize := min(512, len(content))
			mimeType := http.DetectContentType(content[:mimeBufferSize])
			return message.Attachment{
				FileName: name,
				FilePath: name,
				MimeType: mimeType,
				Content:  content,
			}
		}
	}

	// Attempt to parse pasted content as file paths. If possible to parse,
	// all files exist and are valid, add as attachments.
	// Otherwise, paste as text.
	paths := fsext.ParsePastedFiles(msg.Content)
	allExistsAndValid := func() bool {
		if len(paths) == 0 {
			return false
		}
		for _, path := range paths {
			if _, err := os.Stat(path); os.IsNotExist(err) {
				return false
			}
			if !common.IsImagePath(path) && !common.IsAudioPath(path) {
				return false
			}
		}
		return true
	}
	if !allExistsAndValid() {
		prevHeight := m.textarea.Height()
		prevLine, prevCol := m.textarea.Line(), m.textarea.Column()
		cmd := m.updateTextareaWithPrevHeight(msg, prevHeight)
		m.snapComposerCursorOutsideTokens(prevLine, prevCol)
		m.checkBangModeAfterPaste()
		m.reconcileComposerTokensAfterTextEdit()
		return cmd
	}
	if !m.currentModelSupportsImages() && slices.ContainsFunc(paths, common.IsImagePath) {
		return util.ReportWarn("The current model does not support image attachments")
	}
	if !m.currentModelSupportsAudio() && slices.ContainsFunc(paths, common.IsAudioPath) {
		return util.ReportWarn("The current model does not support audio attachments")
	}

	var cmds []tea.Cmd
	for _, path := range paths {
		cmds = append(cmds, m.handleFilePathPaste(path))
	}
	return tea.Batch(cmds...)
}

func hasPasteExceededThreshold(msg tea.PasteMsg) bool {
	var (
		lineCount = 0
		colCount  = 0
	)
	for line := range strings.SplitSeq(msg.Content, "\n") {
		lineCount++
		colCount = max(colCount, len(line))

		if lineCount > pasteLinesThreshold || colCount > pasteColsThreshold {
			return true
		}
	}
	return false
}

// handleFilePathPaste handles a pasted file path.
func (m *UI) handleFilePathPaste(path string) tea.Cmd {
	return func() tea.Msg {
		fileInfo, err := os.Stat(path)
		if err != nil {
			return util.ReportError(err)
		}
		if fileInfo.IsDir() {
			return util.ReportWarn("Cannot attach a directory")
		}
		if fileInfo.Size() > common.MaxAttachmentSize {
			return util.ReportWarn("File is too big (>5mb)")
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return util.ReportError(err)
		}

		mimeBufferSize := min(512, len(content))
		mimeType := http.DetectContentType(content[:mimeBufferSize])
		fileName := filepath.Base(path)
		return message.Attachment{
			FilePath: path,
			FileName: fileName,
			MimeType: mimeType,
			Content:  content,
		}
	}
}

// pasteTextFromClipboard reads text from the system clipboard and returns a
// tea.PasteMsg so it flows through the same paste logic as bracketed paste.
func (m *UI) pasteTextFromClipboard() tea.Msg {
	textData, err := clipboard.Read(clipboard.FormatText)
	if err != nil || len(textData) == 0 {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  "Clipboard is empty or does not contain text",
		}
	}
	return tea.PasteMsg{Content: string(textData)}
}

// pasteImageFromClipboard reads image data from the system clipboard and
// creates an attachment. If no image data is found, it falls back to
// interpreting clipboard text as a file path.
func (m *UI) pasteImageFromClipboard() tea.Msg {
	if !m.currentModelSupportsImages() {
		return util.NewWarnMsg("The current model does not support image attachments")
	}
	imageData, err := clipboard.Read(clipboard.FormatImage)
	if int64(len(imageData)) > common.MaxAttachmentSize {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  "File too large, max 5MB",
		}
	}
	name := fmt.Sprintf("paste_%d.png", m.pasteIdx())
	if err == nil {
		return message.Attachment{
			FilePath: name,
			FileName: name,
			MimeType: mimeOf(imageData),
			Content:  imageData,
		}
	}

	textData, textErr := clipboard.Read(clipboard.FormatText)
	if textErr != nil || len(textData) == 0 {
		return nil // Clipboard is empty or does not contain an image
	}

	path := strings.TrimSpace(string(textData))
	path = strings.ReplaceAll(path, "\\ ", " ")
	if _, statErr := os.Stat(path); statErr != nil {
		return nil // Clipboard does not contain an image or valid file path
	}

	if !common.IsImagePath(path) {
		return util.NewInfoMsg("File type is not a supported image format")
	}

	fileInfo, statErr := os.Stat(path)
	if statErr != nil {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  fmt.Sprintf("Unable to read file: %v", statErr),
		}
	}
	if fileInfo.Size() > common.MaxAttachmentSize {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  "File too large, max 5MB",
		}
	}

	content, readErr := os.ReadFile(path)
	if readErr != nil {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  fmt.Sprintf("Unable to read file: %v", readErr),
		}
	}

	return message.Attachment{
		FilePath: path,
		FileName: filepath.Base(path),
		MimeType: mimeOf(content),
		Content:  content,
	}
}

var pasteRE = regexp.MustCompile(`paste_(\d+).txt`)

func (m *UI) pasteIdx() int {
	result := 0
	for _, at := range m.attachments.List() {
		found := pasteRE.FindStringSubmatch(at.FileName)
		if len(found) == 0 {
			continue
		}
		idx, err := strconv.Atoi(found[1])
		if err == nil {
			result = max(result, idx)
		}
	}
	return result + 1
}

// drawSessionDetails draws the session details in compact mode.
func (m *UI) drawSessionDetails(scr uv.Screen, area uv.Rectangle) {
	m.detailsPanelArea = image.Rectangle{}
	m.detailsFileRects = m.detailsFileRects[:0]
	if m.session == nil {
		return
	}

	s := m.com.Styles

	width := area.Dx() - s.CompactDetails.View.GetHorizontalFrameSize()
	height := area.Dy() - s.CompactDetails.View.GetVerticalFrameSize()

	title := s.CompactDetails.Title.Width(width).MaxHeight(2).Render(m.session.Title)
	blocks := []string{
		title,
		"",
		m.modelInfo(width),
		"",
	}

	detailsHeader := lipgloss.JoinVertical(
		lipgloss.Left,
		blocks...,
	)

	version := s.CompactDetails.Version.Width(width).AlignHorizontal(lipgloss.Right).Render(version.Version)

	remainingHeight := height - lipgloss.Height(detailsHeader) - lipgloss.Height(version)

	const maxSectionWidth = 50
	// Files is the only local panel left: MCP servers and skills belong to
	// the agent, so there is no client-side state to show.
	sectionWidth := max(1, min(maxSectionWidth, width))
	maxItemsPerSection := max(0, remainingHeight-3) // Account for section title and spacing

	hovered := m.detailsHoverFile - 1
	filesSection := m.filesInfo(m.com.Workspace.WorkingDir(), sectionWidth, maxItemsPerSection, false, hovered)
	sections := filesSection
	sections = lipgloss.NewStyle().MaxWidth(width).MaxHeight(max(0, remainingHeight)).Render(sections)

	// Record where the file rows land so pointer hits map back to a file.
	// The section starts with its heading and a blank line, and rows that
	// the height clamp hides are skipped.
	m.detailsPanelArea = area
	contentX := area.Min.X + s.CompactDetails.View.GetPaddingLeft()
	contentY := area.Min.Y + s.CompactDetails.View.GetPaddingTop()
	if s.CompactDetails.View.GetBorderLeft() {
		contentX++
	}
	if s.CompactDetails.View.GetBorderTop() {
		contentY++
	}
	sectionBottom := contentY + lipgloss.Height(detailsHeader) + max(0, remainingHeight)
	fileTop := contentY + lipgloss.Height(detailsHeader) + 2 // heading + blank line
	for i := range m.sessionFiles {
		if i >= maxItemsPerSection {
			break
		}
		y := fileTop + i
		if y >= sectionBottom {
			break
		}
		m.detailsFileRects = append(m.detailsFileRects, image.Rect(
			contentX, y, contentX+sectionWidth, y+1,
		))
	}

	uv.NewStyledString(
		s.CompactDetails.View.
			Width(area.Dx()).
			Render(
				lipgloss.JoinVertical(
					lipgloss.Left,
					detailsHeader,
					sections,
					version,
				),
			),
	).Draw(scr, area)
}

func (m *UI) copyChatHighlight() tea.Cmd {
	text := m.chat.HighlightContent()
	return common.CopyToClipboardWithCallback(
		text,
		"Selected text copied to clipboard",
		func() tea.Msg {
			m.chat.ClearMouse()
			return nil
		},
	)
}

// renderLogo renders the Crush logo with the given styles and dimensions.
func renderLogo(t *styles.Styles, compact bool, width int) string {
	return logo.Render(t.Logo.GradCanvas, version.Version, compact, logo.Opts{
		FieldColor:   t.Logo.FieldColor,
		TitleColorA:  t.Logo.TitleColorA,
		TitleColorB:  t.Logo.TitleColorB,
		CharmColor:   t.Logo.CharmColor,
		VersionColor: t.Logo.VersionColor,
		Width:        width,
	})
}
