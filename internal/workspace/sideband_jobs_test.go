package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/sideband"
)

func jobsFakeFeatures(available bool) map[string]any {
	features := defaultWSFakeFeatures()
	features["jobs"] = map[string]any{
		"version":           1,
		"state":             "ready",
		"methods":           []string{"jobs.list", "jobs.get", "jobs.output", "jobs.kill", "jobs/event"},
		"services":          []string{"jobs"},
		"servicesAvailable": available,
	}
	return features
}

func jobsFakeView(id, owner, label, status string, total int64) map[string]any {
	return map[string]any{
		"id":        id,
		"kind":      "bash",
		"label":     label,
		"owner":     owner,
		"status":    status,
		"progress":  "3/10",
		"detail":    "detail for " + id,
		"startedAt": time.Now().Add(-2 * time.Second).UnixMilli(),
		"output": map[string]any{
			"total":      total,
			"earliest":   0,
			"spillPaths": []string{"/tmp/spill-" + id},
		},
	}
}

func waitJobsUpdate(t *testing.T, w *ACPWorkspace, sessionID string) JobsUpdate {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-w.events:
			update, ok := raw.(JobsUpdate)
			if !ok {
				continue
			}
			if update.SessionID == "" || sessionID == "" || update.SessionID == sessionID {
				return update
			}
		case <-deadline:
			t.Fatalf("timed out waiting for JobsUpdate for session %q", sessionID)
			return JobsUpdate{}
		}
	}
}

func TestWorkspaceSidebandJobsHostRoundTrip(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, jobsFakeFeatures(true))
	w := newSidebandStreamWorkspace(t)
	w.agentName = "dsh"
	w.agentInfo.Name = "dsh"
	require.False(t, w.SidebandJobsAvailable(), "availability must not come from the agent name")
	require.Nil(t, w.Jobs("sess"))

	var mu sync.Mutex
	listCalls := []string{}
	outputSession, outputJob := "", ""
	outputOffset := int64(-1)
	killSession, killJob := "", ""
	killErr := false

	srv.setJobsHandlers(
		func(sessionID string) []any {
			mu.Lock()
			listCalls = append(listCalls, sessionID)
			mu.Unlock()
			label := "npm test"
			if sessionID == "sess" {
				return []any{
					jobsFakeView("bash-1", "sess", label, "running", 1024),
					jobsFakeView("bash-2", "sess", "build", "completed", 0),
				}
			}
			return nil
		},
		func(sessionID, jobID string, offset int64) (any, *wsFakeSidebandRPCError) {
			mu.Lock()
			outputSession, outputJob, outputOffset = sessionID, jobID, offset
			mu.Unlock()
			return map[string]any{
				"jobId": jobID,
				"chunks": []map[string]any{
					{"at": offset, "text": "hello ", "channel": "stdout"},
					{"at": offset + 6, "text": "oops", "channel": "stderr", "gapBefore": true},
				},
				"next":  offset + 10,
				"lossy": true,
				"job":   jobsFakeView(jobID, "sess", "npm test", "running", offset+10),
			}, nil
		},
		func(sessionID, jobID string) (any, *wsFakeSidebandRPCError) {
			mu.Lock()
			killSession, killJob = sessionID, jobID
			returnKillErr := killErr
			mu.Unlock()
			if returnKillErr {
				return nil, &wsFakeSidebandRPCError{
					Code:    sideband.CodeNotFound,
					Message: "Job not found",
					Data:    json.RawMessage(`{"code":"JOB_NOT_FOUND","jobId":"bash-1"}`),
				}
			}
			return map[string]any{"result": "requested"}, nil
		},
	)

	conn := connectWorkspaceSideband(t, w, srv)
	require.True(t, w.SidebandJobsAvailable())
	require.True(t, w.JobsAvailable())
	require.True(t, w.SidebandFeatureAvailable("jobs"))
	require.Contains(t, conn.initRequestedFeatures(), "jobs")
	require.Contains(t, conn.subscribeChannels(), "jobs")

	require.NoError(t, w.RefreshJobs(context.Background(), "sess"))
	waitJobsUpdate(t, w, "sess")
	mu.Lock()
	require.Equal(t, []string{"sess"}, listCalls)
	mu.Unlock()

	jobs := w.Jobs("sess")
	require.Len(t, jobs, 2)
	require.Equal(t, "bash-1", jobs[0].JobID)
	require.Equal(t, "sess", jobs[0].SessionID)
	require.Equal(t, "bash", jobs[0].Kind)
	require.Equal(t, "npm test", jobs[0].Label)
	require.Equal(t, JobStatusRunning, jobs[0].Status)
	require.Equal(t, "3/10", jobs[0].Progress)
	require.Equal(t, "detail for bash-1", jobs[0].Detail)
	require.False(t, jobs[0].StartedAt.IsZero())
	require.True(t, jobs[0].HasOutput)
	require.Equal(t, int64(1024), jobs[0].OutputTotal)
	require.Equal(t, []string{"/tmp/spill-bash-1"}, jobs[0].SpillPaths)
	require.Equal(t, JobStatusCompleted, jobs[1].Status)
	require.False(t, jobs[1].HasOutput)

	// Live events update the cache and emit JobsUpdate. Output events only
	// carry totals.
	require.NoError(t, conn.notify("jobs/event", map[string]any{
		"type":   "progress",
		"source": "registry",
		"job":    jobsFakeView("bash-1", "sess", "npm test", "running", 1024),
	}))
	waitWorkspaceCondition(t, "progress event applied", func() bool {
		jobs := w.Jobs("sess")
		return len(jobs) == 2 && jobs[0].Progress == "3/10"
	})
	waitJobsUpdate(t, w, "sess")

	require.NoError(t, conn.notify("jobs/event", map[string]any{
		"type":   "output",
		"source": "registry",
		"jobId":  "bash-1",
		"owner":  "sess",
		"total":  int64(2048),
	}))
	waitWorkspaceCondition(t, "output event applied", func() bool {
		jobs := w.Jobs("sess")
		return len(jobs) == 2 && jobs[0].OutputTotal == 2048
	})

	require.NoError(t, conn.notify("jobs/event", map[string]any{
		"type":   "registered",
		"source": "registry",
		"job":    jobsFakeView("bash-3", "sess", "lint", "running", 0),
	}))
	waitWorkspaceCondition(t, "registered event applied", func() bool {
		return len(w.Jobs("sess")) == 3
	})

	// jobs.output is non-consuming readAt; the owner is sent as sessionId.
	out, err := w.JobOutput(context.Background(), "bash-1", 7)
	require.NoError(t, err)
	require.Equal(t, "bash-1", out.JobID)
	require.Equal(t, int64(17), out.Next)
	require.True(t, out.Lossy)
	require.Len(t, out.Chunks, 2)
	require.Equal(t, int64(7), out.Chunks[0].At)
	require.Equal(t, "hello ", out.Chunks[0].Text)
	require.Equal(t, "stdout", out.Chunks[0].Channel)
	require.True(t, out.Chunks[1].GapBefore)
	require.Equal(t, "stderr", out.Chunks[1].Channel)
	require.Equal(t, "bash-1", out.Job.JobID)
	mu.Lock()
	require.Equal(t, "sess", outputSession)
	require.Equal(t, "bash-1", outputJob)
	require.Equal(t, int64(7), outputOffset)
	mu.Unlock()

	// Kill requests the RPC with the fenced owner and marks the local row
	// stopping until the settlement event arrives.
	require.NoError(t, w.KillJob(context.Background(), "bash-1"))
	mu.Lock()
	require.Equal(t, "sess", killSession)
	require.Equal(t, "bash-1", killJob)
	mu.Unlock()
	waitWorkspaceCondition(t, "kill marks job stopping", func() bool {
		jobs := w.Jobs("sess")
		return len(jobs) == 3 && jobs[0].Status == JobStatusStopping
	})
	waitJobsUpdate(t, w, "sess")

	require.NoError(t, conn.notify("jobs/event", map[string]any{
		"type":   "settled",
		"source": "registry",
		"job":    jobsFakeView("bash-3", "sess", "lint", "failed", 0),
	}))
	waitWorkspaceCondition(t, "settled event applied", func() bool {
		for _, job := range w.Jobs("sess") {
			if job.JobID == "bash-3" && job.Status == JobStatusFailed {
				return true
			}
		}
		return false
	})

	require.NoError(t, conn.notify("jobs/event", map[string]any{
		"type":   "removed",
		"source": "registry",
		"job":    jobsFakeView("bash-3", "sess", "lint", "failed", 0),
	}))
	waitWorkspaceCondition(t, "removed event applied", func() bool {
		for _, job := range w.Jobs("sess") {
			if job.JobID == "bash-3" {
				return false
			}
		}
		return len(w.Jobs("sess")) == 2
	})

	// Durable events are folded too.
	require.NoError(t, conn.notify("jobs/event", map[string]any{
		"type":      "settled",
		"source":    "session",
		"sessionId": "sess",
		"seq":       12,
		"data": map[string]any{
			"jobId":  "bash-2",
			"label":  "build settled",
			"status": "completed",
		},
	}))
	waitWorkspaceCondition(t, "durable event applied", func() bool {
		for _, job := range w.Jobs("sess") {
			if job.JobID == "bash-2" && job.Label == "build settled" {
				return true
			}
		}
		return false
	})

	// RPC errors preserve code and data.
	mu.Lock()
	killErr = true
	mu.Unlock()
	err = w.KillJob(context.Background(), "bash-1")
	require.Error(t, err)
	var rpcErr *sideband.RPCError
	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, sideband.CodeNotFound, rpcErr.Code)
	require.Contains(t, string(rpcErr.Data), "JOB_NOT_FOUND")

	// Disconnect clears cached state so the UI hides stale rows.
	srv.close()
	conn.close()
	waitWorkspaceCondition(t, "sideband disconnected", func() bool { return !w.SidebandActive() })
	require.Nil(t, w.Jobs("sess"))
	waitJobsUpdate(t, w, "")
}

func TestWorkspaceSidebandJobsAbsentOrServiceUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name     string
		features map[string]any
	}{
		{name: "feature absent", features: defaultWSFakeFeatures()},
		{name: "service unavailable", features: jobsFakeFeatures(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := startWSFakeSidebandWithFeatures(t, tc.features)
			w := newSidebandStreamWorkspace(t)
			w.agentName = "dsh"
			w.agentInfo.Name = "dsh"
			conn := connectWorkspaceSideband(t, w, srv)
			require.Contains(t, conn.initRequestedFeatures(), "jobs", "jobs is requested optionally")
			require.Contains(t, conn.subscribeChannels(), "jobs")
			require.True(t, w.SidebandActive())
			require.False(t, w.SidebandJobsAvailable())
			require.False(t, w.JobsAvailable())
			require.Nil(t, w.Jobs("sess"))

			require.ErrorIs(t, w.RefreshJobs(context.Background(), "sess"), sideband.ErrFeatureUnavailable)
			_, err := w.JobOutput(context.Background(), "bash-1", 0)
			require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
			require.ErrorIs(t, w.KillJob(context.Background(), "bash-1"), sideband.ErrFeatureUnavailable)
		})
	}
}

func TestWorkspaceSidebandJobsRefreshOnReconnectAndSessionDelete(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, jobsFakeFeatures(true))
	w := newSidebandStreamWorkspace(t)
	w.agentName = "dsh"
	w.agentInfo.Name = "dsh"

	var mu sync.Mutex
	calls := 0
	srv.setJobsHandlers(
		func(sessionID string) []any {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			label := "first"
			if n > 1 {
				label = "second"
			}
			return []any{jobsFakeView("bash-1", "sess", label, "running", 0)}
		},
		func(string, string, int64) (any, *wsFakeSidebandRPCError) {
			return map[string]any{"jobId": "bash-1", "chunks": []any{}, "next": 0, "lossy": false, "job": jobsFakeView("bash-1", "sess", "first", "running", 0)}, nil
		},
		func(string, string) (any, *wsFakeSidebandRPCError) {
			return map[string]any{"result": "already-finished"}, nil
		},
	)

	conn1 := connectWorkspaceSideband(t, w, srv)
	require.NoError(t, w.RefreshJobs(context.Background(), "sess"))
	waitJobsUpdate(t, w, "sess")
	require.Equal(t, "first", w.Jobs("sess")[0].Label)

	// Drop the transport; the sideband loop reconnects and refreshes the
	// session the UI asked about before.
	conn1.close()
	conn2 := srv.waitConn(t)
	conn2.waitSubscribed(t)
	waitWorkspaceCondition(t, "jobs refreshed after reconnect", func() bool {
		jobs := w.Jobs("sess")
		return len(jobs) == 1 && jobs[0].Label == "second"
	})
	mu.Lock()
	require.GreaterOrEqual(t, calls, 2)
	mu.Unlock()

	// Deleting a session forgets its cached jobs.
	require.NoError(t, w.DeleteSession(context.Background(), "sess"))
	require.Nil(t, w.Jobs("sess"))
}

func TestWorkspaceSidebandJobsOutputRPCError(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, jobsFakeFeatures(true))
	w := newSidebandStreamWorkspace(t)
	srv.setJobsHandlers(
		func(string) []any {
			return []any{jobsFakeView("bash-1", "sess", "npm test", "running", 10)}
		},
		func(sessionID, jobID string, offset int64) (any, *wsFakeSidebandRPCError) {
			return nil, &wsFakeSidebandRPCError{
				Code:    sideband.CodeInvalidParams,
				Message: "offset must be non-negative",
				Data:    json.RawMessage(`{"code":"INVALID_OFFSET"}`),
			}
		},
		nil,
	)
	connectWorkspaceSideband(t, w, srv)
	require.NoError(t, w.RefreshJobs(context.Background(), "sess"))
	_, err := w.JobOutput(context.Background(), "bash-1", 5)
	require.Error(t, err)
	var rpcErr *sideband.RPCError
	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, sideband.CodeInvalidParams, rpcErr.Code)
	require.True(t, errors.Is(err, rpcErr))
}
