package exporter

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/xykong/macos-sensor-exporter/internal/model"
	"github.com/xykong/macos-sensor-exporter/internal/platform"
)

const (
	defaultAcquireTimeout = 10 * time.Second
	defaultCloseTimeout   = 3 * time.Second
)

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

// Engine orchestrates all enabled collectors with singleflight deduplication,
// caller-independent bounded acquisitions, generation-consistent TTL caching,
// per-collector error isolation, and bounded graceful shutdown.
type Engine struct {
	collectors     []model.Collector
	cacheTTL       time.Duration
	acquireTimeout time.Duration
	logger         *slog.Logger

	rootCtx    context.Context
	rootCancel context.CancelFunc

	sf singleflight.Group

	mu           sync.Mutex
	closing      bool
	closed       bool
	inFlightWG   sync.WaitGroup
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
		logger:         logger,
		rootCtx:        rootCtx,
		rootCancel:     rootCancel,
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

// BeginShutdown rejects new acquisitions and cancels the shared acquisition context
// without waiting, allowing HTTP handlers to unblock before Close drains active work.
func (e *Engine) BeginShutdown() {
	e.mu.Lock()
	e.closing = true
	e.mu.Unlock()
	e.rootCancel()
}

// Close stops new work, waits up to defaultCloseTimeout for active acquisitions to drain,
// and closes every collector implementing Closer strictly after the last user finishes.
func (e *Engine) Close() {
	_ = e.CloseWithTimeout(defaultCloseTimeout)
}

// CloseWithTimeout stops new work, cancels active Go-level loops, drains in-flight
// acquisitions up to timeout, and closes all Closer collectors once drained.
// If a native C call remains blocked past timeout, collector closure is deferred to
// a background completion watcher so shutdown still returns within bounded time.
func (e *Engine) CloseWithTimeout(timeout time.Duration) error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closing = true
	e.mu.Unlock()

	e.rootCancel()

	done := make(chan struct{})
	go func() {
		e.inFlightWG.Wait()
		close(done)
	}()

	closeAll := func() {
		for _, col := range e.collectors {
			if cl, ok := col.(Closer); ok {
				cl.Close()
			}
		}
		e.mu.Lock()
		e.closed = true
		e.mu.Unlock()
	}

	if timeout <= 0 {
		timeout = defaultCloseTimeout
	}

	select {
	case <-done:
		closeAll()
		return nil
	case <-time.After(timeout):
		e.logger.Warn("engine shutdown drain timed out waiting for blocked collector; deferring close", "timeout", timeout)
		go func() {
			<-done
			closeAll()
		}()
		return fmt.Errorf("engine close drain timed out after %s", timeout)
	}
}

// CollectSnapshot returns an immutable generation-consistent snapshot bundle.
// Concurrent callers coalesce onto a single bounded engine-owned acquisition via DoChan,
// so canceling one caller's context unblocks only that caller without aborting other waiters
// or caching canceled generations.
func (e *Engine) CollectSnapshot(ctx context.Context) (*PublishedSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	e.mu.Lock()
	if e.closing {
		e.mu.Unlock()
		return nil, context.Canceled
	}
	if e.cacheTTL > 0 && e.cached != nil && time.Since(e.cachedAt) < e.cacheTTL {
		pub := e.cached
		e.mu.Unlock()
		return pub, nil
	}
	e.mu.Unlock()

	ch := e.sf.DoChan("scrape", func() (any, error) {
		e.mu.Lock()
		if e.closing {
			e.mu.Unlock()
			return nil, context.Canceled
		}
		// Recheck TTL inside the flight to avoid redundant scrapes after a paused miss.
		if e.cacheTTL > 0 && e.cached != nil && time.Since(e.cachedAt) < e.cacheTTL {
			pub := e.cached
			e.mu.Unlock()
			return pub, nil
		}
		acqTimeout := e.acquireTimeout
		if acqTimeout <= 0 {
			acqTimeout = defaultAcquireTimeout
		}
		// Register active flight under mutex BEFORE releasing to eliminate any Close() race.
		e.inFlightWG.Add(1)
		e.mu.Unlock()
		defer e.inFlightWG.Done()

		acqCtx, cancel := context.WithTimeout(e.rootCtx, acqTimeout)
		defer cancel()

		snap := e.runAll(acqCtx)
		if err := acqCtx.Err(); err != nil {
			// Never publish or cache canceled or timed-out partial generations.
			return nil, err
		}

		e.mu.Lock()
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
		if !e.closing {
			e.cached = pub
			e.cachedAt = time.Now()
		}
		e.mu.Unlock()
		return pub, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*PublishedSnapshot), nil
	}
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
			truncated = partials[idx].IOReport.OverflowCount > 0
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
		if p.IOReport.Available {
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
