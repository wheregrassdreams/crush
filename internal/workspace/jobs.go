package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandJobsFeature = "jobs"
	sidebandJobsChannel = "jobs"

	sidebandJobsListMethod   = "jobs.list"
	sidebandJobsOutputMethod = "jobs.output"
	sidebandJobsKillMethod   = "jobs.kill"
	sidebandJobsEventMethod  = "jobs/event"
)

// JobStatus is the lifecycle state of a background job reported through the
// sideband jobs feature.
type JobStatus string

const (
	// JobStatusRunning means the job is still producing output.
	JobStatusRunning JobStatus = "running"
	// JobStatusStopping means a stop was requested and settlement is pending.
	JobStatusStopping JobStatus = "stopping"
	// JobStatusCompleted means the job exited successfully.
	JobStatusCompleted JobStatus = "completed"
	// JobStatusFailed means the job exited with a failure.
	JobStatusFailed JobStatus = "failed"
	// JobStatusKilled means the job was killed.
	JobStatusKilled JobStatus = "killed"
	// JobStatusUnknown means the server reported a state this frontend does
	// not model.
	JobStatusUnknown JobStatus = "unknown"
)

// BackgroundJob is one sideband background process projection.
type BackgroundJob struct {
	// JobID is the server-assigned job id (JobView.id).
	JobID string
	// SessionID is the owning session id, empty for unowned jobs.
	SessionID string
	// Kind is the job kind, for example "bash".
	Kind string
	// Label is the human-readable label, for example the command line.
	Label string
	// Status is the current lifecycle state.
	Status JobStatus
	// Progress is the optional progress text.
	Progress string
	// Detail is the optional terminal reason or error detail.
	Detail string
	// StartedAt is when the job started, zero when not reported.
	StartedAt time.Time
	// FinishedAt is when the job settled, zero while running or unreported.
	FinishedAt time.Time
	// HasOutput reports whether output bytes are available.
	HasOutput bool
	// OutputTotal is the total retained output byte count reported so far.
	OutputTotal int64
	// SpillPaths are the server-side spill files, when reported.
	SpillPaths []string
}

// JobOutputChunk is one retained chunk of job output with its absolute byte
// offset.
type JobOutputChunk struct {
	At        int64
	Text      string
	Channel   string
	GapBefore bool
}

// JobOutput is one non-consuming jobs.output read.
type JobOutput struct {
	JobID  string
	Chunks []JobOutputChunk
	Next   int64
	Lossy  bool
	Job    BackgroundJob
}

// JobHost is the optional capability a workspace implements when background
// jobs can be listed and controlled through the sideband jobs feature. A
// frontend type-asserts for it and hides the section while it answers with no
// jobs or is unavailable.
type JobHost interface {
	// Jobs returns the cached jobs visible to sessionID in display order.
	// It performs no IO.
	Jobs(sessionID string) []BackgroundJob
	// RefreshJobs fetches the current jobs visible to sessionID through
	// jobs.list and updates the cache. It returns ErrFeatureUnavailable when
	// the sideband handshake/channel does not provide jobs.
	RefreshJobs(ctx context.Context, sessionID string) error
	// JobOutput reads retained job output from offset without advancing the
	// model's consuming cursor (sideband jobs.output / readAt).
	JobOutput(ctx context.Context, jobID string, offset int64) (JobOutput, error)
	// KillJob requests that a running job be stopped through jobs.kill.
	KillJob(ctx context.Context, jobID string) error
}

// JobsUpdate announces that the cached background job set changed. An empty
// SessionID means a global change (for example reconnect or disconnect) that
// can affect every session.
type JobsUpdate struct {
	SessionID string
}

type sidebandJobOutputView struct {
	Total      int64    `json:"total"`
	Earliest   int64    `json:"earliest"`
	SpillPaths []string `json:"spillPaths"`
}

type sidebandJobView struct {
	ID               string                 `json:"id"`
	Kind             string                 `json:"kind"`
	Label            string                 `json:"label"`
	Owner            string                 `json:"owner"`
	OutputLimitBytes int64                  `json:"outputLimitBytes"`
	Status           string                 `json:"status"`
	Progress         string                 `json:"progress"`
	Detail           string                 `json:"detail"`
	StartedAt        int64                  `json:"startedAt"`
	FinishedAt       int64                  `json:"finishedAt"`
	Output           *sidebandJobOutputView `json:"output"`
}

type sidebandJobEvent struct {
	Type      string           `json:"type"`
	Source    string           `json:"source"`
	SessionID string           `json:"sessionId"`
	Job       *sidebandJobView `json:"job"`
	JobID     string           `json:"jobId"`
	Owner     string           `json:"owner"`
	Total     int64            `json:"total"`
	Data      json.RawMessage  `json:"data"`
}

type sidebandDurableJobData struct {
	Job        *sidebandJobView       `json:"job"`
	ID         string                 `json:"id"`
	JobID      string                 `json:"jobId"`
	Kind       string                 `json:"kind"`
	Label      string                 `json:"label"`
	Title      string                 `json:"title"`
	Owner      string                 `json:"owner"`
	Status     string                 `json:"status"`
	Progress   string                 `json:"progress"`
	Detail     string                 `json:"detail"`
	StartedAt  int64                  `json:"startedAt"`
	FinishedAt int64                  `json:"finishedAt"`
	Output     *sidebandJobOutputView `json:"output"`
}

type backgroundJobEntry struct {
	job BackgroundJob
	seq uint64
}

// SidebandJobsAvailable reports whether the active sideband connection
// negotiated the ready jobs feature and subscribed to its channel. It is
// derived from the handshake/subscription only, never from the agent name.
func (w *ACPWorkspace) SidebandJobsAvailable() bool {
	return w.SidebandFeatureAvailable(sidebandJobsFeature)
}

// JobsAvailable reports whether background jobs can currently be listed and
// controlled through sideband.
func (w *ACPWorkspace) JobsAvailable() bool {
	return w.SidebandJobsAvailable()
}

func (w *ACPWorkspace) sidebandClient() *sideband.Client {
	w.sideband.mu.Lock()
	defer w.sideband.mu.Unlock()
	return w.sideband.client
}

// Jobs returns the cached jobs visible to sessionID in first-seen order. It
// implements JobHost.
func (w *ACPWorkspace) Jobs(sessionID string) []BackgroundJob {
	if !w.jobsAvailable() {
		return nil
	}
	w.jobsMu.Lock()
	defer w.jobsMu.Unlock()
	return w.jobsLocked(sessionID)
}

func (w *ACPWorkspace) jobsAvailable() bool {
	return w.SidebandJobsAvailable()
}

func (w *ACPWorkspace) jobsLocked(sessionID string) []BackgroundJob {
	var entries []backgroundJobEntry
	appendJobs := func(jobs map[string]backgroundJobEntry) {
		for _, entry := range jobs {
			entries = append(entries, entry)
		}
	}
	if sessionID == "" {
		for _, jobs := range w.jobOwned {
			appendJobs(jobs)
		}
	} else {
		appendJobs(w.jobOwned[sessionID])
	}
	appendJobs(w.jobUnowned)
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].seq != entries[j].seq {
			return entries[i].seq < entries[j].seq
		}
		return entries[i].job.JobID < entries[j].job.JobID
	})
	if len(entries) == 0 {
		return nil
	}
	out := make([]BackgroundJob, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.job.JobID == "" || seen[entry.job.JobID] {
			continue
		}
		seen[entry.job.JobID] = true
		out = append(out, cloneBackgroundJob(entry.job))
	}
	return out
}

func cloneBackgroundJob(job BackgroundJob) BackgroundJob {
	job.SpillPaths = append([]string(nil), job.SpillPaths...)
	return job
}

func backgroundJobFromView(view sidebandJobView) BackgroundJob {
	job := BackgroundJob{
		JobID:      view.ID,
		SessionID:  view.Owner,
		Kind:       view.Kind,
		Label:      view.Label,
		Status:     backgroundJobStatus(view.Status),
		Progress:   view.Progress,
		Detail:     view.Detail,
		StartedAt:  unixMillisTime(view.StartedAt),
		FinishedAt: unixMillisTime(view.FinishedAt),
	}
	if view.Output != nil {
		job.OutputTotal = view.Output.Total
		job.HasOutput = view.Output.Total > 0
		job.SpillPaths = append([]string(nil), view.Output.SpillPaths...)
	}
	return job
}

func backgroundJobStatus(status string) JobStatus {
	switch JobStatus(strings.ToLower(strings.TrimSpace(status))) {
	case JobStatusRunning:
		return JobStatusRunning
	case JobStatusStopping:
		return JobStatusStopping
	case JobStatusCompleted:
		return JobStatusCompleted
	case JobStatusFailed:
		return JobStatusFailed
	case JobStatusKilled:
		return JobStatusKilled
	default:
		return JobStatusUnknown
	}
}

func unixMillisTime(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// RefreshJobs fetches the jobs visible to sessionID through jobs.list and
// updates the cache. It implements JobHost.
func (w *ACPWorkspace) RefreshJobs(ctx context.Context, sessionID string) error {
	if sessionID != "" {
		w.jobsMu.Lock()
		if w.jobTracked == nil {
			w.jobTracked = make(map[string]bool)
		}
		w.jobTracked[sessionID] = true
		w.jobsMu.Unlock()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !w.jobsAvailable() {
		return fmt.Errorf("%w: %s", sideband.ErrFeatureUnavailable, sidebandJobsFeature)
	}
	client := w.sidebandClient()
	if client == nil {
		return sideband.ErrDisconnected
	}
	params := map[string]any{}
	if sessionID != "" {
		params["sessionId"] = sessionID
	}
	var result struct {
		Jobs []sidebandJobView `json:"jobs"`
	}
	if err := client.Call(ctx, sidebandJobsListMethod, params, &result); err != nil {
		return err
	}
	converted := make([]BackgroundJob, 0, len(result.Jobs))
	for _, view := range result.Jobs {
		converted = append(converted, backgroundJobFromView(view))
	}
	w.jobsMu.Lock()
	if sessionID == "" {
		w.jobOwned = make(map[string]map[string]backgroundJobEntry)
		w.jobUnowned = make(map[string]backgroundJobEntry)
	} else {
		delete(w.jobOwned, sessionID)
		w.jobUnowned = make(map[string]backgroundJobEntry)
	}
	for _, job := range converted {
		w.upsertJobLocked(job)
	}
	w.jobsMu.Unlock()
	w.emit(JobsUpdate{SessionID: sessionID})
	return nil
}

// JobOutput reads retained output for jobID starting at offset without
// advancing the model's consuming cursor. It implements JobHost.
func (w *ACPWorkspace) JobOutput(ctx context.Context, jobID string, offset int64) (JobOutput, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !w.jobsAvailable() {
		return JobOutput{}, fmt.Errorf("%w: %s", sideband.ErrFeatureUnavailable, sidebandJobsFeature)
	}
	client := w.sidebandClient()
	if client == nil {
		return JobOutput{}, sideband.ErrDisconnected
	}
	params := map[string]any{
		"jobId":  jobID,
		"offset": offset,
	}
	owner, found := w.jobOwner(jobID)
	if found && owner != "" {
		params["sessionId"] = owner
	}
	var result struct {
		JobID  string            `json:"jobId"`
		Chunks []json.RawMessage `json:"chunks"`
		Next   int64             `json:"next"`
		Lossy  bool              `json:"lossy"`
		Job    *sidebandJobView  `json:"job"`
	}
	if err := client.Call(ctx, sidebandJobsOutputMethod, params, &result); err != nil {
		return JobOutput{}, err
	}
	chunks := make([]JobOutputChunk, 0, len(result.Chunks))
	for _, raw := range result.Chunks {
		var chunk struct {
			At        int64  `json:"at"`
			Text      string `json:"text"`
			Channel   string `json:"channel"`
			GapBefore bool   `json:"gapBefore"`
		}
		if err := json.Unmarshal(raw, &chunk); err != nil {
			return JobOutput{}, fmt.Errorf("sideband: decode jobs.output chunk: %w", err)
		}
		chunks = append(chunks, JobOutputChunk{
			At:        chunk.At,
			Text:      chunk.Text,
			Channel:   chunk.Channel,
			GapBefore: chunk.GapBefore,
		})
	}
	out := JobOutput{
		JobID:  result.JobID,
		Chunks: chunks,
		Next:   result.Next,
		Lossy:  result.Lossy,
	}
	if out.JobID == "" {
		out.JobID = jobID
	}
	if result.Job != nil {
		job := backgroundJobFromView(*result.Job)
		w.jobsMu.Lock()
		w.upsertJobLocked(job)
		w.jobsMu.Unlock()
		out.Job = cloneBackgroundJob(job)
	} else if cached, ok := w.cachedJob(jobID); ok {
		out.Job = cached
	}
	return out, nil
}

// KillJob requests that jobID be stopped through jobs.kill. It implements
// JobHost.
func (w *ACPWorkspace) KillJob(ctx context.Context, jobID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !w.jobsAvailable() {
		return fmt.Errorf("%w: %s", sideband.ErrFeatureUnavailable, sidebandJobsFeature)
	}
	client := w.sidebandClient()
	if client == nil {
		return sideband.ErrDisconnected
	}
	params := map[string]any{"jobId": jobID}
	owner, found := w.jobOwner(jobID)
	if found && owner != "" {
		params["sessionId"] = owner
	}
	var result struct {
		Result string `json:"result"`
	}
	if err := client.Call(ctx, sidebandJobsKillMethod, params, &result); err != nil {
		return err
	}
	if result.Result == "requested" {
		w.jobsMu.Lock()
		changedOwner, changed := w.setJobStatusLocked(jobID, JobStatusStopping)
		w.jobsMu.Unlock()
		if changed {
			w.emit(JobsUpdate{SessionID: changedOwner})
		}
	}
	return nil
}

func (w *ACPWorkspace) cachedJob(jobID string) (BackgroundJob, bool) {
	w.jobsMu.Lock()
	defer w.jobsMu.Unlock()
	if entry, ok := w.jobUnowned[jobID]; ok {
		return cloneBackgroundJob(entry.job), true
	}
	for _, jobs := range w.jobOwned {
		if entry, ok := jobs[jobID]; ok {
			return cloneBackgroundJob(entry.job), true
		}
	}
	return BackgroundJob{}, false
}

func (w *ACPWorkspace) jobOwner(jobID string) (string, bool) {
	if jobID == "" {
		return "", false
	}
	w.jobsMu.Lock()
	defer w.jobsMu.Unlock()
	if _, ok := w.jobUnowned[jobID]; ok {
		return "", true
	}
	for sessionID, jobs := range w.jobOwned {
		if _, ok := jobs[jobID]; ok {
			return sessionID, true
		}
	}
	return "", false
}

func (w *ACPWorkspace) setJobStatusLocked(jobID string, status JobStatus) (string, bool) {
	if entry, ok := w.jobUnowned[jobID]; ok {
		if entry.job.Status == status {
			return "", false
		}
		entry.job.Status = status
		w.jobUnowned[jobID] = entry
		return "", true
	}
	for sessionID, jobs := range w.jobOwned {
		entry, ok := jobs[jobID]
		if !ok {
			continue
		}
		if entry.job.Status == status {
			return sessionID, false
		}
		entry.job.Status = status
		jobs[jobID] = entry
		return sessionID, true
	}
	return "", false
}

func (w *ACPWorkspace) upsertJobLocked(job BackgroundJob) {
	if job.JobID == "" {
		return
	}
	owner := job.SessionID
	if owner == "" {
		// Older or unowned events may omit the owner. Keep an existing owned
		// job in its session instead of moving it to the global bucket.
		for sessionID, jobs := range w.jobOwned {
			if _, ok := jobs[job.JobID]; ok {
				owner = sessionID
				break
			}
		}
	}
	if owner == "" {
		if w.jobUnowned == nil {
			w.jobUnowned = make(map[string]backgroundJobEntry)
		}
		if entry, ok := w.jobUnowned[job.JobID]; ok {
			entry.job = cloneBackgroundJob(job)
			entry.job.SessionID = ""
			w.jobUnowned[job.JobID] = entry
			return
		}
		w.jobSeq++
		job.SessionID = ""
		w.jobUnowned[job.JobID] = backgroundJobEntry{job: cloneBackgroundJob(job), seq: w.jobSeq}
		return
	}
	if w.jobOwned == nil {
		w.jobOwned = make(map[string]map[string]backgroundJobEntry)
	}
	jobs := w.jobOwned[owner]
	if jobs == nil {
		jobs = make(map[string]backgroundJobEntry)
		w.jobOwned[owner] = jobs
	}
	if entry, ok := jobs[job.JobID]; ok {
		entry.job = cloneBackgroundJob(job)
		entry.job.SessionID = owner
		jobs[job.JobID] = entry
	} else {
		w.jobSeq++
		job.SessionID = owner
		jobs[job.JobID] = backgroundJobEntry{job: cloneBackgroundJob(job), seq: w.jobSeq}
	}
	delete(w.jobUnowned, job.JobID)
	for sessionID, other := range w.jobOwned {
		if sessionID != owner {
			delete(other, job.JobID)
		}
	}
}

func (w *ACPWorkspace) removeJobLocked(jobID, owner string) (string, bool) {
	if jobID == "" {
		return "", false
	}
	removed := false
	if _, ok := w.jobUnowned[jobID]; ok {
		delete(w.jobUnowned, jobID)
		removed = true
	}
	for sessionID, jobs := range w.jobOwned {
		if owner != "" && sessionID != owner {
			continue
		}
		if _, ok := jobs[jobID]; ok {
			delete(jobs, jobID)
			removed = true
			if owner == "" {
				owner = sessionID
			}
		}
	}
	return owner, removed
}

func (w *ACPWorkspace) updateJobOutputLocked(jobID, owner string, total int64) (string, bool) {
	if jobID == "" {
		return owner, false
	}
	if entry, ok := w.jobUnowned[jobID]; ok {
		entry.job.OutputTotal = total
		entry.job.HasOutput = total > 0 || entry.job.HasOutput
		w.jobUnowned[jobID] = entry
		return "", true
	}
	if owner != "" {
		if jobs := w.jobOwned[owner]; jobs != nil {
			if entry, ok := jobs[jobID]; ok {
				entry.job.OutputTotal = total
				entry.job.HasOutput = total > 0 || entry.job.HasOutput
				jobs[jobID] = entry
				return owner, true
			}
		}
	}
	for sessionID, jobs := range w.jobOwned {
		if entry, ok := jobs[jobID]; ok {
			entry.job.OutputTotal = total
			entry.job.HasOutput = total > 0 || entry.job.HasOutput
			jobs[jobID] = entry
			return sessionID, true
		}
	}
	return owner, false
}

// handleSidebandJobNotification processes one jobs/event notification. It
// runs on the sideband read loop and must never issue a blocking RPC.
func (w *ACPWorkspace) handleSidebandJobNotification(params json.RawMessage) {
	var event sidebandJobEvent
	if err := json.Unmarshal(params, &event); err != nil {
		slog.Debug("Sideband: ignoring malformed jobs/event notification", "error", err)
		return
	}
	if event.Source == "session" {
		w.handleDurableSidebandJobEvent(event)
		return
	}
	switch event.Type {
	case "registered", "progress", "stopping", "settled":
		if event.Job == nil {
			return
		}
		job := backgroundJobFromView(*event.Job)
		if job.SessionID == "" {
			job.SessionID = event.Owner
		}
		if event.Type == "settled" && job.Status == JobStatusUnknown {
			job.Status = JobStatusCompleted
		}
		w.jobsMu.Lock()
		w.upsertJobLocked(job)
		owner := job.SessionID
		w.jobsMu.Unlock()
		w.emit(JobsUpdate{SessionID: owner})
	case "removed":
		jobID := event.JobID
		owner := event.Owner
		if event.Job != nil {
			if event.Job.ID != "" {
				jobID = event.Job.ID
			}
			if event.Job.Owner != "" {
				owner = event.Job.Owner
			}
		}
		w.jobsMu.Lock()
		changedOwner, changed := w.removeJobLocked(jobID, owner)
		w.jobsMu.Unlock()
		if changed {
			w.emit(JobsUpdate{SessionID: changedOwner})
		}
	case "output":
		w.jobsMu.Lock()
		owner, changed := w.updateJobOutputLocked(event.JobID, event.Owner, event.Total)
		w.jobsMu.Unlock()
		if changed {
			if owner == "" {
				owner = event.Owner
			}
			w.emit(JobsUpdate{SessionID: owner})
		}
	}
}

func (w *ACPWorkspace) handleDurableSidebandJobEvent(event sidebandJobEvent) {
	owner := event.SessionID
	if event.Job != nil {
		job := backgroundJobFromView(*event.Job)
		if job.SessionID == "" {
			job.SessionID = owner
		}
		if event.Type == "settled" && job.Status == JobStatusUnknown {
			job.Status = JobStatusCompleted
		}
		w.jobsMu.Lock()
		w.upsertJobLocked(job)
		w.jobsMu.Unlock()
		w.emit(JobsUpdate{SessionID: owner})
		return
	}
	if len(event.Data) > 0 {
		var data sidebandDurableJobData
		if err := json.Unmarshal(event.Data, &data); err == nil {
			if job, ok := backgroundJobFromDurableData(data, owner); ok {
				if event.Type == "settled" && job.Status == JobStatusUnknown {
					job.Status = JobStatusCompleted
				}
				w.jobsMu.Lock()
				w.upsertJobLocked(job)
				w.jobsMu.Unlock()
				w.emit(JobsUpdate{SessionID: owner})
				return
			}
		}
	}
	// A durable event without a usable projection still means the job set
	// changed; refresh the owning session off the read loop.
	w.emit(JobsUpdate{SessionID: owner})
	if owner != "" && w.jobsAvailable() && w.ctx != nil {
		ctx := w.ctx
		go func() {
			if err := w.RefreshJobs(ctx, owner); err != nil &&
				!errors.Is(err, sideband.ErrFeatureUnavailable) &&
				!errors.Is(err, context.Canceled) {
				slog.Debug("Sideband: jobs refresh after durable event failed", "error", err, "sessionId", owner)
			}
		}()
	}
}

func backgroundJobFromDurableData(data sidebandDurableJobData, owner string) (BackgroundJob, bool) {
	if data.Job != nil {
		job := backgroundJobFromView(*data.Job)
		if job.SessionID == "" {
			job.SessionID = owner
		}
		return job, job.JobID != ""
	}
	id := data.ID
	if id == "" {
		id = data.JobID
	}
	if id == "" {
		return BackgroundJob{}, false
	}
	view := sidebandJobView{
		ID:         id,
		Kind:       data.Kind,
		Label:      data.Label,
		Owner:      data.Owner,
		Status:     data.Status,
		Progress:   data.Progress,
		Detail:     data.Detail,
		StartedAt:  data.StartedAt,
		FinishedAt: data.FinishedAt,
		Output:     data.Output,
	}
	if view.Label == "" {
		view.Label = data.Title
	}
	if view.Owner == "" {
		view.Owner = owner
	}
	return backgroundJobFromView(view), true
}

// clearSidebandJobs drops the cached jobs and announces the change so the UI
// hides stale rows after a disconnect.
func (w *ACPWorkspace) clearSidebandJobs() {
	w.jobsMu.Lock()
	hadJobs := len(w.jobUnowned) > 0
	if !hadJobs {
		for _, jobs := range w.jobOwned {
			if len(jobs) > 0 {
				hadJobs = true
				break
			}
		}
	}
	w.jobOwned = nil
	w.jobUnowned = nil
	w.jobsMu.Unlock()
	if hadJobs {
		w.emit(JobsUpdate{SessionID: ""})
	}
}

// forgetSidebandJobs cleans up cached state for a deleted session.
func (w *ACPWorkspace) forgetSidebandJobs(sessionID string) {
	if sessionID == "" {
		return
	}
	w.jobsMu.Lock()
	had := len(w.jobOwned[sessionID]) > 0
	delete(w.jobOwned, sessionID)
	delete(w.jobTracked, sessionID)
	w.jobsMu.Unlock()
	if had {
		w.emit(JobsUpdate{SessionID: sessionID})
	}
}

// refreshSidebandJobsOnAttach refreshes sessions the UI has asked about
// before, so a reconnect catches up without a fresh session switch.
func (w *ACPWorkspace) refreshSidebandJobsOnAttach() {
	if !w.jobsAvailable() || w.ctx == nil {
		return
	}
	w.jobsMu.Lock()
	sessions := make([]string, 0, len(w.jobTracked))
	for sessionID := range w.jobTracked {
		sessions = append(sessions, sessionID)
	}
	w.jobsMu.Unlock()
	if len(sessions) == 0 {
		return
	}
	ctx := w.ctx
	go func() {
		for _, sessionID := range sessions {
			if ctx.Err() != nil {
				return
			}
			if err := w.RefreshJobs(ctx, sessionID); err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, sideband.ErrFeatureUnavailable) {
					return
				}
				slog.Debug("Sideband: jobs refresh on reconnect failed", "error", err, "sessionId", sessionID)
			}
		}
	}()
}
