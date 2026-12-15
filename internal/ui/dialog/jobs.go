package dialog

import (
	"context"
	"errors"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// JobOutputID is the identifier for the background job output dialog.
const JobOutputID = "job-output"

const (
	jobOutputDialogMaxWidth  = 84
	jobOutputDialogMaxHeight = 24
	jobOutputMaxLines        = 14

	jobDialogRequestTimeout = 10 * time.Second
)

type jobOutputLoadedMsg struct {
	jobID  string
	output workspace.JobOutput
	err    error
}

type jobKilledMsg struct {
	jobID string
	err   error
}

// JobOutput is a scrollable overlay for one background job. It loads output
// through jobs.output on open and on refresh, shows the current status, and
// offers a two-step confirmation before requesting a kill for a running job.
type JobOutput struct {
	com *common.Common

	job         workspace.BackgroundJob
	chunks      []workspace.JobOutputChunk
	next        int64
	lossy       bool
	loading     bool
	killAsked   bool
	killPending bool
	errText     string

	scroll    int
	maxScroll int
	help      help.Model
	backdrop

	keyMap struct {
		Close,
		Refresh,
		Kill,
		ConfirmKill,
		CancelKill,
		Up,
		Down,
		PageUp,
		PageDown,
		Home,
		End key.Binding
	}
}

var (
	_ Dialog         = (*JobOutput)(nil)
	_ BackdropCloser = (*JobOutput)(nil)
	_ help.KeyMap    = (*JobOutput)(nil)
)

// NewJobOutput creates the output overlay for job. The caller is expected to
// run the command returned by Load immediately so the first paint fills in
// output and fresh status.
func NewJobOutput(com *common.Common, job workspace.BackgroundJob) *JobOutput {
	d := &JobOutput{
		com:     com,
		job:     job,
		loading: true,
	}
	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	d.help = h

	d.keyMap.Close = CloseKey
	d.keyMap.Close.SetHelp("esc", "close")
	d.keyMap.Refresh = key.NewBinding(
		key.WithKeys("r"),
		key.WithHelp("r", "refresh"),
	)
	d.keyMap.Kill = key.NewBinding(
		key.WithKeys("x"),
		key.WithHelp("x", "kill"),
	)
	d.keyMap.ConfirmKill = key.NewBinding(
		key.WithKeys("y", "Y", "enter"),
		key.WithHelp("y", "confirm kill"),
	)
	d.keyMap.CancelKill = key.NewBinding(
		key.WithKeys("n", "N", "esc"),
		key.WithHelp("n", "cancel"),
	)
	d.keyMap.Up = key.NewBinding(
		key.WithKeys("up", "k"),
		key.WithHelp("↑/k", "up"),
	)
	d.keyMap.Down = key.NewBinding(
		key.WithKeys("down", "j"),
		key.WithHelp("↓/j", "down"),
	)
	d.keyMap.PageUp = key.NewBinding(
		key.WithKeys("pgup"),
		key.WithHelp("pgup", "page up"),
	)
	d.keyMap.PageDown = key.NewBinding(
		key.WithKeys("pgdown"),
		key.WithHelp("pgdown", "page down"),
	)
	d.keyMap.Home = key.NewBinding(
		key.WithKeys("home"),
		key.WithHelp("home", "top"),
	)
	d.keyMap.End = key.NewBinding(
		key.WithKeys("end"),
		key.WithHelp("end", "bottom"),
	)
	return d
}

// ID implements Dialog.
func (*JobOutput) ID() string { return JobOutputID }

// Job returns the job projection shown by the dialog.
func (d *JobOutput) Job() workspace.BackgroundJob { return d.job }

// OutputText returns the sanitized output loaded so far.
func (d *JobOutput) OutputText() string { return d.outputText() }

// Loading reports whether a load or refresh is in flight.
func (d *JobOutput) Loading() bool { return d.loading }

// ErrText returns the last inline error, if any.
func (d *JobOutput) ErrText() string { return d.errText }

// Load returns a command that reads jobs.output from offset zero.
func (d *JobOutput) Load() tea.Cmd {
	jobID := d.job.JobID
	ws := d.com.Workspace
	return func() tea.Msg {
		host, ok := ws.(workspace.JobHost)
		if !ok {
			return jobOutputLoadedMsg{jobID: jobID, err: errors.New("background jobs are not available")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), jobDialogRequestTimeout)
		defer cancel()
		out, err := host.JobOutput(ctx, jobID, 0)
		return jobOutputLoadedMsg{jobID: jobID, output: out, err: err}
	}
}

func (d *JobOutput) killCmd() tea.Cmd {
	jobID := d.job.JobID
	ws := d.com.Workspace
	return func() tea.Msg {
		host, ok := ws.(workspace.JobHost)
		if !ok {
			return jobKilledMsg{jobID: jobID, err: errors.New("background jobs are not available")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), jobDialogRequestTimeout)
		defer cancel()
		return jobKilledMsg{jobID: jobID, err: host.KillJob(ctx, jobID)}
	}
}

func (d *JobOutput) canKill() bool {
	return d.job.Status == workspace.JobStatusRunning
}

func (d *JobOutput) setScroll(delta int) {
	d.scroll = max(0, min(d.maxScroll, d.scroll+delta))
}

// HandleMsg implements Dialog.
func (d *JobOutput) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case jobOutputLoadedMsg:
		if msg.jobID != d.job.JobID {
			return nil
		}
		d.loading = false
		if msg.err != nil {
			d.errText = util.FormatError(msg.err)
			return ActionCmd{Cmd: util.ReportWarn("Could not load job output: " + d.errText)}
		}
		d.errText = ""
		d.chunks = msg.output.Chunks
		d.next = msg.output.Next
		d.lossy = msg.output.Lossy
		if msg.output.Job.JobID != "" {
			updated := msg.output.Job
			if updated.Label == "" {
				updated.Label = d.job.Label
			}
			if updated.Kind == "" {
				updated.Kind = d.job.Kind
			}
			if updated.SessionID == "" {
				updated.SessionID = d.job.SessionID
			}
			if updated.Progress == "" {
				updated.Progress = d.job.Progress
			}
			if updated.Detail == "" {
				updated.Detail = d.job.Detail
			}
			if updated.StartedAt.IsZero() {
				updated.StartedAt = d.job.StartedAt
			}
			if updated.Status == workspace.JobStatusUnknown && d.job.Status != "" {
				updated.Status = d.job.Status
			}
			d.job = updated
		}
		d.scroll = min(d.scroll, d.maxScroll)
		return nil

	case jobKilledMsg:
		if msg.jobID != d.job.JobID {
			return nil
		}
		d.killPending = false
		if msg.err != nil {
			d.errText = util.FormatError(msg.err)
			return ActionCmd{Cmd: util.ReportWarn("Could not stop job: " + d.errText)}
		}
		if d.job.Status == workspace.JobStatusRunning {
			d.job.Status = workspace.JobStatusStopping
		}
		return ActionCmd{Cmd: util.ReportInfo("Stop requested for " + jobDialogLabel(d.job))}

	case tea.MouseClickMsg:
		if d.backdrop.clickedOutside(msg) {
			return ActionClose{}
		}
	case common.CoalescedWheelMsg:
		if msg.DeltaY != 0 {
			d.setScroll(common.WheelLines(msg.DeltaY))
		}
	case tea.KeyPressMsg:
		if d.killAsked {
			switch {
			case key.Matches(msg, d.keyMap.ConfirmKill):
				d.killAsked = false
				d.killPending = true
				d.errText = ""
				return ActionCmd{Cmd: d.killCmd()}
			case key.Matches(msg, d.keyMap.CancelKill):
				d.killAsked = false
			}
			return nil
		}
		switch {
		case key.Matches(msg, d.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, d.keyMap.Refresh):
			if d.loading {
				return nil
			}
			d.loading = true
			d.errText = ""
			return ActionCmd{Cmd: d.Load()}
		case key.Matches(msg, d.keyMap.Kill):
			if d.canKill() && !d.killPending {
				d.killAsked = true
			}
		case key.Matches(msg, d.keyMap.Up):
			d.setScroll(-1)
		case key.Matches(msg, d.keyMap.Down):
			d.setScroll(1)
		case key.Matches(msg, d.keyMap.PageUp):
			d.setScroll(-max(1, min(jobOutputMaxLines, d.maxScroll)))
		case key.Matches(msg, d.keyMap.PageDown):
			d.setScroll(max(1, min(jobOutputMaxLines, d.maxScroll)))
		case key.Matches(msg, d.keyMap.Home):
			d.scroll = 0
		case key.Matches(msg, d.keyMap.End):
			d.scroll = d.maxScroll
		}
	}
	return nil
}

// HandlesHover implements HoverDialog. The output has no hoverable rows, so
// the terminal does not need all-motion reporting just for this dialog.
func (*JobOutput) HandlesHover() bool { return false }

func (d *JobOutput) outputText() string {
	var b strings.Builder
	if d.lossy {
		b.WriteString("[earlier output was truncated]\n")
	}
	for _, chunk := range d.chunks {
		if chunk.GapBefore {
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
				b.WriteString("\n")
			}
			if b.Len() > 0 || d.lossy {
				b.WriteString("…\n")
			}
		}
		b.WriteString(chunk.Text)
	}
	return util.SanitizeText(b.String())
}

func (d *JobOutput) statusText() string {
	status := jobDialogStateLabel(d.job.Status)
	if d.job.Progress != "" {
		status += " · " + d.job.Progress
	}
	if elapsed := jobDialogElapsed(d.job, d.com.Now()); elapsed != "" {
		status += " · " + elapsed
	}
	if d.job.Detail != "" {
		status += " · " + d.job.Detail
	}
	if d.killPending {
		status += " · stopping…"
	}
	if d.loading {
		status += " · loading…"
	}
	return status
}

func jobDialogLabel(job workspace.BackgroundJob) string {
	label := strings.TrimSpace(job.Label)
	if label == "" {
		label = strings.TrimSpace(job.Kind)
	}
	if label == "" {
		label = strings.TrimSpace(job.JobID)
	}
	if label == "" {
		label = "job"
	}
	return label
}

func jobDialogStateLabel(status workspace.JobStatus) string {
	switch status {
	case workspace.JobStatusRunning:
		return "running"
	case workspace.JobStatusStopping:
		return "stopping"
	case workspace.JobStatusCompleted:
		return "completed"
	case workspace.JobStatusFailed:
		return "failed"
	case workspace.JobStatusKilled:
		return "killed"
	default:
		return "unknown"
	}
}

// LiveElapsed returns the live elapsed label and whether it changes with
// wall time (a running or stopping job with a start time and no finish
// stamp). Static jobs return false even when they show an elapsed value.
func (d *JobOutput) LiveElapsed(now time.Time) (string, bool) {
	if !jobDialogTimerLive(d.job) {
		return "", false
	}
	return jobDialogElapsed(d.job, now), true
}

func jobDialogTimerLive(job workspace.BackgroundJob) bool {
	if job.StartedAt.IsZero() || !job.FinishedAt.IsZero() {
		return false
	}
	return job.Status == workspace.JobStatusRunning || job.Status == workspace.JobStatusStopping
}

func jobDialogElapsed(job workspace.BackgroundJob, now time.Time) string {
	if job.StartedAt.IsZero() {
		return ""
	}
	end := job.FinishedAt
	if end.IsZero() {
		end = now
	}
	if end.Before(job.StartedAt) {
		return common.FormatDuration(0)
	}
	return common.FormatDuration(end.Sub(job.StartedAt))
}

// Draw implements Dialog.
func (d *JobOutput) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := d.com.Styles
	frame := t.Dialog.View
	width := max(0, min(jobOutputDialogMaxWidth, area.Dx()-frame.GetHorizontalBorderSize()))
	innerWidth := max(0, width-frame.GetHorizontalFrameSize())

	labelView := t.Dialog.PrimaryText.Width(innerWidth).Render(
		ansi.Truncate(jobDialogLabel(d.job), innerWidth, "…"),
	)
	statusView := t.Dialog.SecondaryText.Width(innerWidth).Render(d.statusText())
	var errView string
	if d.errText != "" {
		errView = t.Status.ErrorMessage.Width(innerWidth).Render(d.errText)
	}

	headerHeight := lipgloss.Height(labelView) + lipgloss.Height(statusView)
	if errView != "" {
		headerHeight += lipgloss.Height(errView)
	}
	titleHeight := lipgloss.Height(t.Dialog.Title.Render(" "))
	helpLine := renderDialogHelp(t, &d.help, d, innerWidth)
	helpHeight := lipgloss.Height(helpLine)
	gaps := 4 // title/label, label/status, status/output, output/help
	if errView != "" {
		gaps++
	}
	overhead := frame.GetVerticalFrameSize() + titleHeight + helpHeight +
		t.Dialog.HelpView.GetVerticalFrameSize() + headerHeight + gaps
	visibleLines := jobOutputMaxLines
	if available := area.Dy() - overhead; available < visibleLines {
		visibleLines = max(1, available)
	}
	if area.Dy() <= 0 || innerWidth <= 0 {
		visibleLines = 1
	}

	text := d.outputText()
	if text == "" {
		switch {
		case d.loading:
			text = "Loading output…"
		case d.canKill() || d.job.Status == workspace.JobStatusStopping:
			text = "No output yet."
		default:
			text = "No output."
		}
	}
	lines := wrapJobOutput(t, text, innerWidth)
	totalLines := len(lines)
	scrollbar := totalLines > visibleLines
	if scrollbar {
		widthLines := max(1, innerWidth-1)
		lines = wrapJobOutput(t, text, widthLines)
		totalLines = len(lines)
	}
	d.maxScroll = max(0, totalLines-visibleLines)
	d.scroll = max(0, min(d.scroll, d.maxScroll))
	end := min(totalLines, d.scroll+visibleLines)
	visible := strings.Join(lines[min(d.scroll, totalLines):end], "\n")
	outputView := visible
	if scrollbar {
		outputView = joinScrollbar(t, outputView, visibleLines, totalLines, visibleLines, d.scroll)
	}

	rc := NewRenderContext(t, width)
	rc.Title = "Job Output"
	rc.Gap = 1
	rc.AddPart(labelView)
	rc.AddPart(statusView)
	if errView != "" {
		rc.AddPart(errView)
	}
	rc.AddPart(outputView)
	rc.Help = helpLine

	view := rc.Render()
	d.backdrop.setFrame(area, view)
	DrawCenterCursor(scr, area, view, nil)
	return nil
}

func wrapJobOutput(t *styles.Styles, text string, width int) []string {
	if width <= 0 {
		return []string{""}
	}
	rendered := t.Dialog.PrimaryText.Width(width).Render(text)
	lines := strings.Split(rendered, "\n")
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

// ShortHelp implements help.KeyMap.
func (d *JobOutput) ShortHelp() []key.Binding {
	if d.killAsked {
		return []key.Binding{d.keyMap.ConfirmKill, d.keyMap.CancelKill}
	}
	bindings := []key.Binding{d.keyMap.Up, d.keyMap.Down, d.keyMap.Refresh}
	if d.canKill() && !d.killPending {
		bindings = append(bindings, d.keyMap.Kill)
	}
	bindings = append(bindings, d.keyMap.Close)
	return bindings
}

// FullHelp implements help.KeyMap.
func (d *JobOutput) FullHelp() [][]key.Binding {
	if d.killAsked {
		return [][]key.Binding{{d.keyMap.ConfirmKill, d.keyMap.CancelKill}}
	}
	bindings := []key.Binding{
		d.keyMap.Up, d.keyMap.Down, d.keyMap.PageUp, d.keyMap.PageDown,
		d.keyMap.Home, d.keyMap.End, d.keyMap.Refresh,
	}
	if d.canKill() && !d.killPending {
		bindings = append(bindings, d.keyMap.Kill)
	}
	return [][]key.Binding{bindings, {d.keyMap.Close}}
}
