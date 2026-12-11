package jobs

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/haloka/TableFold/internal/i18n"
)

// JobState tracks lifecycle state of a background task.
type JobState string

const (
	StateQueued    JobState = "queued"
	StateRunning   JobState = "running"
	StateDone      JobState = "done"
	StateFailed    JobState = "failed"
	StateCancelled JobState = "cancelled"
)

const maxJobLogLines = 500

// Job describes a trackable, cancellable background DBA operation.
type Job struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Title      string   `json:"title"`
	ConnID     string   `json:"connId"`
	State      JobState `json:"state"`
	Progress   float64  `json:"progress"` // 0..1 or -1 when indeterminate
	DoneItems  int64    `json:"done"`
	TotalItems int64    `json:"total"`
	Logs       []string `json:"logs"`
	Result     any      `json:"result,omitempty"`
	Error      string   `json:"error,omitempty"`
	StartedAt  int64    `json:"startedAt"`
	FinishedAt int64    `json:"finishedAt,omitempty"`
}

// JobEvent is emitted to SSE / Wails subscribers when a job updates or finishes.
type JobEvent struct {
	Type string `json:"type"` // "job:progress" | "job:done"
	Job  Job    `json:"job"`
}

type jobEntry struct {
	mu     sync.RWMutex
	job    Job
	cancel context.CancelFunc
}

// Reporter allows background workers to report throttled progress and ring-buffered log lines.
type Reporter struct {
	mgr      *Manager
	entry    *jobEntry
	mu       sync.Mutex
	lastEmit time.Time
}

func (r *Reporter) JobID() string {
	if r == nil || r.entry == nil {
		return ""
	}
	r.entry.mu.RLock()
	id := r.entry.job.ID
	r.entry.mu.RUnlock()
	return id
}

func (r *Reporter) Log(line string) {
	if line == "" {
		return
	}
	stamped := fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), line)
	r.entry.mu.Lock()
	logs := append(r.entry.job.Logs, stamped)
	if len(logs) > maxJobLogLines {
		logs = append([]string(nil), logs[len(logs)-maxJobLogLines:]...)
	}
	r.entry.job.Logs = logs
	snap := cloneJob(r.entry.job)
	r.entry.mu.Unlock()
	r.emitThrottled(snap, false)
}

func (r *Reporter) SetProgress(progress float64, done, total int64) {
	r.entry.mu.Lock()
	r.entry.job.Progress = progress
	r.entry.job.DoneItems = done
	r.entry.job.TotalItems = total
	snap := cloneJob(r.entry.job)
	r.entry.mu.Unlock()
	r.emitThrottled(snap, false)
}

func (r *Reporter) emitThrottled(snap Job, force bool) {
	r.mu.Lock()
	now := time.Now()
	if !force && now.Sub(r.lastEmit) < 250*time.Millisecond {
		r.mu.Unlock()
		return
	}
	r.lastEmit = now
	r.mu.Unlock()
	r.mgr.broadcast(JobEvent{Type: "job:progress", Job: snap})
}

// Manager runs and stores cancellable background DBA tasks with live event broadcasting.
type Manager struct {
	mu   sync.RWMutex
	seq  int64
	jobs map[string]*jobEntry

	subMu sync.Mutex
	subs  map[chan JobEvent]struct{}
}

func NewManager() *Manager {
	return &Manager{
		jobs: map[string]*jobEntry{},
		subs: map[chan JobEvent]struct{}{},
	}
}

// Start launches fn asynchronously under a cancellable context and returns the initial Job snapshot.
func (m *Manager) Start(connID, kind, title string, fn func(ctx context.Context, rep *Reporter) (any, error)) Job {
	return m.StartCtx(context.Background(), connID, kind, title, fn)
}

// StartCtx launches fn asynchronously while preserving parentCtx's i18n Locale on an independent cancellable context.
func (m *Manager) StartCtx(parentCtx context.Context, connID, kind, title string, fn func(ctx context.Context, rep *Reporter) (any, error)) Job {
	loc := i18n.FromContext(parentCtx)
	ctx, cancel := context.WithCancel(i18n.WithLocale(context.Background(), loc))

	m.mu.Lock()
	m.pruneLocked()
	m.seq++
	id := fmt.Sprintf("job-%d-%d", time.Now().UnixMilli(), m.seq)
	entry := &jobEntry{
		job: Job{
			ID:        id,
			Kind:      kind,
			Title:     title,
			ConnID:    connID,
			State:     StateRunning,
			Progress:  -1,
			Logs:      []string{},
			StartedAt: time.Now().UnixMilli(),
		},
		cancel: cancel,
	}
	m.jobs[id] = entry
	snap := cloneJob(entry.job)
	m.mu.Unlock()

	rep := &Reporter{mgr: m, entry: entry}
	rep.Log(i18n.TLocale(loc, "jobs.started", title))
	m.broadcast(JobEvent{Type: "job:progress", Job: snap})

	go func() {
		defer cancel()
		res, err := fn(ctx, rep)
		now := time.Now().UnixMilli()

		entry.mu.Lock()
		entry.job.FinishedAt = now
		switch {
		case err != nil && ctx.Err() != nil:
			entry.job.State = StateCancelled
			entry.job.Error = i18n.TLocale(loc, "jobs.cancelled")
		case err != nil:
			entry.job.State = StateFailed
			entry.job.Error = err.Error()
		default:
			entry.job.State = StateDone
			entry.job.Progress = 1
			entry.job.Result = res
		}
		finalSnap := cloneJob(entry.job)
		entry.mu.Unlock()

		m.broadcast(JobEvent{Type: "job:done", Job: finalSnap})
	}()

	return snap
}

// RunSync runs fn immediately and records the completed Job for uniform Task Center visibility.
func (m *Manager) RunSync(ctx context.Context, connID, kind, title string, fn func(ctx context.Context, rep *Reporter) (any, error)) (Job, error) {
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()

	m.mu.Lock()
	m.pruneLocked()
	m.seq++
	id := fmt.Sprintf("job-%d-%d", time.Now().UnixMilli(), m.seq)
	entry := &jobEntry{
		job: Job{
			ID:        id,
			Kind:      kind,
			Title:     title,
			ConnID:    connID,
			State:     StateRunning,
			Progress:  -1,
			Logs:      []string{},
			StartedAt: time.Now().UnixMilli(),
		},
		cancel: cancel,
	}
	m.jobs[id] = entry
	m.mu.Unlock()

	rep := &Reporter{mgr: m, entry: entry}
	res, err := fn(cctx, rep)

	entry.mu.Lock()
	entry.job.FinishedAt = time.Now().UnixMilli()
	if err != nil {
		if cctx.Err() != nil {
			entry.job.State = StateCancelled
		} else {
			entry.job.State = StateFailed
		}
		entry.job.Error = err.Error()
	} else {
		entry.job.State = StateDone
		entry.job.Progress = 1
		entry.job.Result = res
	}
	snap := cloneJob(entry.job)
	entry.mu.Unlock()

	m.broadcast(JobEvent{Type: "job:done", Job: snap})
	return snap, err
}

func (m *Manager) List() []Job {
	m.mu.RLock()
	out := make([]Job, 0, len(m.jobs))
	for _, entry := range m.jobs {
		entry.mu.RLock()
		out = append(out, cloneJob(entry.job))
		entry.mu.RUnlock()
	}
	m.mu.RUnlock()

	// Sort newest first.
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].StartedAt > out[i].StartedAt {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func (m *Manager) Get(id string) (Job, bool) {
	m.mu.RLock()
	entry, ok := m.jobs[id]
	m.mu.RUnlock()
	if !ok {
		return Job{}, false
	}
	entry.mu.RLock()
	snap := cloneJob(entry.job)
	entry.mu.RUnlock()
	return snap, true
}

func (m *Manager) Cancel(id string) bool {
	m.mu.RLock()
	entry, ok := m.jobs[id]
	m.mu.RUnlock()
	if !ok {
		return false
	}
	entry.mu.RLock()
	running := entry.job.State == StateRunning || entry.job.State == StateQueued
	entry.mu.RUnlock()
	if !running {
		return false
	}
	entry.cancel()
	return true
}

// Subscribe returns a buffered channel of JobEvents and an unsubscribe callback.
func (m *Manager) Subscribe() (<-chan JobEvent, func()) {
	ch := make(chan JobEvent, 64)
	m.subMu.Lock()
	m.subs[ch] = struct{}{}
	m.subMu.Unlock()
	return ch, func() {
		m.subMu.Lock()
		if _, ok := m.subs[ch]; ok {
			delete(m.subs, ch)
			close(ch)
		}
		m.subMu.Unlock()
	}
}

func (m *Manager) broadcast(ev JobEvent) {
	m.subMu.Lock()
	defer m.subMu.Unlock()
	for ch := range m.subs {
		select {
		case ch <- ev:
		default:
			// Drop oldest event under slow UI client to never stall workers.
		}
	}
}

func (m *Manager) pruneLocked() {
	if len(m.jobs) <= 64 {
		return
	}
	cutoff := time.Now().Add(-2 * time.Hour).UnixMilli()
	for id, entry := range m.jobs {
		entry.mu.RLock()
		done := entry.job.State != StateRunning && entry.job.FinishedAt > 0 && entry.job.FinishedAt < cutoff
		entry.mu.RUnlock()
		if done {
			delete(m.jobs, id)
		}
	}
}

func cloneJob(j Job) Job {
	c := j
	if j.Logs != nil {
		c.Logs = append([]string(nil), j.Logs...)
	}
	return c
}
