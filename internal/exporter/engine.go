package exporter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/xykong/macos-sensor-exporter/internal/model"
	"github.com/xykong/macos-sensor-exporter/internal/platform"
)

const (
	defaultAcquireTimeout = 10 * time.Second
	defaultStallGrace     = 30 * time.Second
	defaultCloseTimeout   = 3 * time.Second
)

// ErrNativeStall indicates an active native acquisition remained wedged past both its
// acquisition deadline and the stall grace window, triggering a bounded self-exit so
// LaunchAgent/supervisor KeepAlive can restart a clean process.
var ErrNativeStall = errors.New("native hardware acquisition permanently stalled; exiting for supervisor restart")

// BuildInfo carries compile-time version metadata injected via ldflags.
type BuildInfo struct {
	Version   string
	Commit    string
	Date      string
	GoVersion string
}

// Closer can be implemented by collectors that hold OS handles requiring cleanup on shutdown.
type Closer interface {
	Close()
}

// PublishedSnapshot is an immutable generation-consistent publication bundling a hardware
// snapshot with its exact cumulative drop counts and real acquisition counter.
type PublishedSnapshot struct {
	Snapshot     *model.Snapshot
	DroppedTotal map[string]uint64
	ScrapesTotal uint64
	Generation   uint64
}

// scrapeFlight represents one in-flight hardware acquisition shared across callers via a
// single broadcast done channel (O(1) memory regardless of waiter count or timeout waves).
type scrapeFlight struct {
	done     chan struct{}
	deadline time.Time
	pub      *PublishedSnapshot
	err      error
}

// Engine orchestrates all enabled collectors with O(1) single-channel flight coalescing,
// caller-independent bounded acquisitions, generation-consistent TTL caching,
// per-collector error isolation, and once-only bounded graceful shutdown.
type Engine struct {
	collectors     []model.Collector
	cacheTTL       time.Duration
	acquireTimeout time.Duration
	stallGrace     time.Duration
	logger         *slog.Logger

	rootCtx    context.Context
	rootCancel context.CancelFunc

	fatalStallOnce sync.Once
	fatalStallCh   chan struct{}

	mu           sync.Mutex
	closing      bool
	activeFlight *scrapeFlight
	inFlightWG   sync.WaitGroup
	closeOnce    sync.Once
	closeDone    chan struct{}
	cached       *PublishedSnapshot
	cachedAt     time.Time
	generation   uint64
	scrapesTotal uint64
	droppedTotal map[string]uint64
}

// NewEngine creates a new scrape orchestration engine.
func NewEngine(collectors []model.Collector, cacheTTL time.Duration, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	rootCtx, rootCancel := context.WithCancel(context.Background())
	return &Engine{
		collectors:     collectors,
		cacheTTL:       cacheTTL,
		acquireTimeout: defaultAcquireTimeout,
		stallGrace:     defaultStallGrace,
		logger:         logger,
		rootCtx:        rootCtx,
		rootCancel:     rootCancel,
		fatalStallCh:   make(chan struct{}),
		closeDone:      make(chan struct{}),
		droppedTotal:   make(map[string]uint64, len(collectors)),
	}
}

// SetAcquireTimeout overrides the bounded acquisition timeout (useful for tests).
func (e *Engine) SetAcquireTimeout(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if d > 0 {
		e.acquireTimeout = d
	}
}

// SetStallGrace overrides how long a stalled native flight may remain wedged past
// its deadline before FatalStall() fires for supervised process restart.
func (e *Engine) SetStallGrace(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if d > 0 {
		e.stallGrace = d
	}
}

// FatalStall returns a channel that is closed once if an active native acquisition
// stays wedged past its deadline + stallGrace without completing.
func (e *Engine) FatalStall() <-chan struct{} {
	return e.fatalStallCh
}

// BeginShutdown rejects new acquisitions and cancels the shared acquisition context
// without waiting, allowing HTTP handlers to unblock before Close drains active work.
func (e *Engine) BeginShutdown() {
	e.mu.Lock()
	e.closing = true
	e.mu.Unlock()
	e.rootCancel()
}

// Close stops new work, waits up to defaultCloseTimeout for active acquisitions and
// collector cleanup to complete, and ensures every Closer runs at most once.
func (e *Engine) Close() {
	_ = e.CloseWithTimeout(defaultCloseTimeout)
}

// CloseWithTimeout stops new work, cancels Go-level loops, and starts a single shared
// drain-and-close goroutine under sync.Once. Both draining and Closer.Close() are bounded
// by timeout; concurrent or retried calls share the same completion channel and never
// invoke Closer.Close() more than once.
func (e *Engine) CloseWithTimeout(timeout time.Duration) error {
	e.mu.Lock()
	e.closing = true
	e.mu.Unlock()

	e.rootCancel()

	e.closeOnce.Do(func() {
		go func() {
			e.inFlightWG.Wait()
			for _, col := range e.collectors {
				if cl, ok := col.(Closer); ok {
					cl.Close()
				}
			}
			close(e.closeDone)
		}()
	})

	if timeout <= 0 {
		timeout = defaultCloseTimeout
	}

	select {
	case <-e.closeDone:
		return nil
	case <-time.After(timeout):
		e.logger.Warn("engine shutdown timed out waiting for drain/close; cleanup continues once unblocked", "timeout", timeout)
		return fmt.Errorf("engine close timed out after %s", timeout)
	}
}

// IsStalled reports whether an active native acquisition has exceeded its bounded
// deadline (used by /healthz to signal supervised restart on a permanently wedged driver).
func (e *Engine) IsStalled() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.activeFlight != nil && !time.Now().Before(e.activeFlight.deadline)
}

// waitForFlight blocks until f finishes, the shared flight deadline elapses,
// the engine begins shutting down, or the caller's own context is canceled.
func (e *Engine) waitForFlight(ctx context.Context, f *scrapeFlight) (*PublishedSnapshot, error) {
	rem := time.Until(f.deadline)
	if rem <= 0 {
		return nil, context.DeadlineExceeded
	}
	timer := time.NewTimer(rem)
	defer timer.Stop()

	select {
	case <-f.done:
		return f.pub, f.err
	case <-e.rootCtx.Done():
		return nil, context.Canceled
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, context.DeadlineExceeded
	}
}

// CollectSnapshot returns an immutable generation-consistent snapshot bundle.
// Concurrent callers share one broadcast done channel (O(1) memory, zero retained waiter slices)
// and share the single lock-anchored absolute flight deadline and shutdown signal.
// If an active native acquisition stalls past its deadline, current and subsequent callers
// fail promptly with context.DeadlineExceeded without stacking waiters or starting overlapping
// native calls; if it remains wedged past stallGrace, FatalStall() fires for supervised restart.
func (e *Engine) CollectSnapshot(ctx context.Context) (*PublishedSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	e.mu.Lock()
	now := time.Now()
	if e.closing {
		e.mu.Unlock()
		return nil, context.Canceled
	}
	if e.cacheTTL > 0 && e.cached != nil && now.Sub(e.cachedAt) < e.cacheTTL {
		pub := e.cached
		e.mu.Unlock()
		return pub, nil
	}
	if e.activeFlight != nil {
		f := e.activeFlight
		if !now.Before(f.deadline) {
			e.mu.Unlock()
			return nil, context.DeadlineExceeded
		}
		e.mu.Unlock()
		return e.waitForFlight(ctx, f)
	}

	acqTimeout := e.acquireTimeout
	if acqTimeout <= 0 {
		acqTimeout = defaultAcquireTimeout
	}
	f := &scrapeFlight{
		done:     make(chan struct{}),
		deadline: now.Add(acqTimeout),
	}
	e.activeFlight = f
	e.inFlightWG.Add(1)
	e.mu.Unlock()

	go e.runFlight(f)

	return e.waitForFlight(ctx, f)
}

func (e *Engine) runFlight(f *scrapeFlight) {
	defer e.inFlightWG.Done()

	e.mu.Lock()
	grace := e.stallGrace
	e.mu.Unlock()
	if grace <= 0 {
		grace = defaultStallGrace
	}

	// Single zero-overhead per-flight watchdog: fires ONLY if this native flight remains
	// wedged past f.deadline + grace, enabling automatic LaunchAgent KeepAlive recovery
	// without overlapping native calls or concurrent Close().
	waitUntilFatal := time.Until(f.deadline) + grace
	if waitUntilFatal < time.Millisecond {
		waitUntilFatal = time.Millisecond
	}
	stallTimer := time.AfterFunc(waitUntilFatal, func() {
		e.mu.Lock()
		stillWedged := e.activeFlight == f && !e.closing && !time.Now().Before(f.deadline)
		e.mu.Unlock()
		if stillWedged {
			e.logger.Error("native hardware acquisition permanently stalled; triggering bounded exit for supervisor restart",
				"deadline", f.deadline, "grace", grace)
			e.fatalStallOnce.Do(func() {
				close(e.fatalStallCh)
			})
		}
	})
	defer stallTimer.Stop()

	acqCtx, cancel := context.WithDeadline(e.rootCtx, f.deadline)
	defer cancel()

	snap := e.runAll(acqCtx)

	e.mu.Lock()
	err := acqCtx.Err()
	if err == nil && !time.Now().Before(f.deadline) {
		err = context.DeadlineExceeded
	}
	if err != nil || e.closing {
		// Never publish or cache canceled, shutting-down, or past-deadline generations.
		if err == nil {
			err = context.Canceled
		}
		f.err = err
		if e.activeFlight == f {
			e.activeFlight = nil
		}
		e.mu.Unlock()
		close(f.done)
		return
	}

	e.generation++
	e.scrapesTotal++
	snap.Generation = e.generation
	for _, st := range snap.Collectors {
		e.droppedTotal[st.Name] += st.DroppedReadings
	}
	pub := &PublishedSnapshot{
		Snapshot:     snap,
		DroppedTotal: e.copyDropsLocked(),
		ScrapesTotal: e.scrapesTotal,
		Generation:   e.generation,
	}
	e.cached = pub
	e.cachedAt = time.Now()
	f.pub = pub
	if e.activeFlight == f {
		e.activeFlight = nil
	}
	e.mu.Unlock()
	close(f.done)
}

func (e *Engine) copyDropsLocked() map[string]uint64 {
	out := make(map[string]uint64, len(e.droppedTotal))
	for k, v := range e.droppedTotal {
		out[k] = v
	}
	return out
}

func (e *Engine) runAll(ctx context.Context) *model.Snapshot {
	hw := platform.Detect()
	n := len(e.collectors)

	// Run independent collectors into isolated partial snapshots,
	// then merge deterministically in collector registration order.
	partials := make([]model.Snapshot, n)
	stats := make([]model.CollectorStats, n)

	// Schedule in two bounded lanes to keep OS thread / Mach port footprint minimal:
	//   Lane 1: hid (the only ~160ms IOHID IPC collector)
	//   Lane 2: all other fast collectors sequentially (~15-30ms combined)
	// End-to-end latency stays max(hid, fast_lane) without spawning 8+ CGo OS threads.
	runOne := func(idx int, c model.Collector) {
		start := time.Now()
		dropped, err := c.Collect(ctx, &partials[idx])
		dur := time.Since(start)

		truncated := false
		switch c.Name() {
		case "smc":
			truncated = partials[idx].SMCTrunc
		case "hid":
			truncated = partials[idx].HIDTrunc
		case "gpu":
			truncated = partials[idx].GPUTrunc
		case "storage":
			truncated = partials[idx].StorageTrunc
		case "ioreport":
			truncated = partials[idx].IOReport.OverflowCount > 0 ||
				partials[idx].IOReport.OverflowSaturated ||
				partials[idx].IOReport.ResetOverflow
		}

		st := model.CollectorStats{
			Name:            c.Name(),
			Duration:        dur,
			Success:         err == nil,
			DroppedReadings: dropped,
			Truncated:       truncated,
		}
		if err != nil {
			st.Error = err.Error()
			e.logger.Warn("collector failed", "collector", c.Name(), "duration", dur, "error", err)
		} else {
			e.logger.Debug("collector succeeded", "collector", c.Name(), "duration", dur, "dropped", dropped, "truncated", truncated)
		}
		stats[idx] = st
	}

	var wg sync.WaitGroup
	selfIdx := -1
	fastIdxs := make([]int, 0, n)
	for i, col := range e.collectors {
		partials[i].Hardware = hw
		switch col.Name() {
		case "self":
			selfIdx = i
		case "hid":
			wg.Add(1)
			go func(idx int, c model.Collector) {
				defer wg.Done()
				runOne(idx, c)
			}(i, col)
		default:
			fastIdxs = append(fastIdxs, i)
		}
	}

	for _, idx := range fastIdxs {
		if ctx.Err() != nil {
			break
		}
		runOne(idx, e.collectors[idx])
	}
	wg.Wait()

	// Sample self observability last so Mach port / RSS reflect post-scrape steady state.
	if selfIdx >= 0 && ctx.Err() == nil {
		runOne(selfIdx, e.collectors[selfIdx])
	}

	snap := &model.Snapshot{
		CollectedAt: time.Now().UTC(),
		Hardware:    hw,
		Collectors:  stats,
	}
	for i := range partials {
		p := &partials[i]
		snap.Readings = append(snap.Readings, p.Readings...)
		if p.SMCTrunc {
			snap.SMCTrunc = true
		}
		if p.HIDTrunc {
			snap.HIDTrunc = true
		}
		if p.HasFanCount {
			snap.FanCount = p.FanCount
			snap.HasFanCount = true
		}
		snap.Fans = append(snap.Fans, p.Fans...)
		if p.FanForce != nil {
			snap.FanForce = p.FanForce
		}
		if p.Thermal.Available {
			snap.Thermal = p.Thermal
		}
		snap.GPUs = append(snap.GPUs, p.GPUs...)
		if p.GPUTrunc {
			snap.GPUTrunc = true
		}
		if p.Battery.Present {
			snap.Battery = p.Battery
		}
		snap.Storage = append(snap.Storage, p.Storage...)
		if p.StorageTrunc {
			snap.StorageTrunc = true
		}
		if p.IOReport.Available || p.IOReport.OverflowCount > 0 || p.IOReport.OverflowSaturated || p.IOReport.ResetOverflow {
			snap.IOReport = p.IOReport
		}
		if p.GUISession.Available {
			snap.GUISession = p.GUISession
		}
		if p.Self.Available {
			snap.Self = p.Self
		}
	}

	return snap
}
