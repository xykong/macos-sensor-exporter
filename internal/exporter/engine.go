package exporter

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/xykong/macos-sensor-exporter/internal/model"
	"github.com/xykong/macos-sensor-exporter/internal/platform"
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

// Engine orchestrates all enabled collectors with singleflight deduplication,
// optional short TTL caching, per-collector error isolation, and monotonic drop counters.
type Engine struct {
	collectors []model.Collector
	cacheTTL   time.Duration
	logger     *slog.Logger

	sf singleflight.Group

	mu           sync.Mutex
	cachedSnap   *model.Snapshot
	cachedAt     time.Time
	droppedTotal map[string]uint64
}

// NewEngine creates a new scrape orchestration engine.
func NewEngine(collectors []model.Collector, cacheTTL time.Duration, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	return &Engine{
		collectors:   collectors,
		cacheTTL:     cacheTTL,
		logger:       logger,
		droppedTotal: make(map[string]uint64, len(collectors)),
	}
}

// Close releases resources held by any collector implementing Closer.
func (e *Engine) Close() {
	for _, col := range e.collectors {
		if cl, ok := col.(Closer); ok {
			cl.Close()
		}
	}
}

// CollectSnapshot returns a coherent hardware snapshot, coalescing concurrent callers
// via singleflight and serving cached snapshots within cacheTTL.
func (e *Engine) CollectSnapshot(ctx context.Context) (*model.Snapshot, map[string]uint64) {
	if e.cacheTTL > 0 {
		e.mu.Lock()
		if e.cachedSnap != nil && time.Since(e.cachedAt) < e.cacheTTL {
			snap := e.cachedSnap
			drops := e.copyDropsLocked()
			e.mu.Unlock()
			return snap, drops
		}
		e.mu.Unlock()
	}

	v, _, _ := e.sf.Do("scrape", func() (any, error) {
		snap := e.runAll(ctx)
		e.mu.Lock()
		e.cachedSnap = snap
		e.cachedAt = time.Now()
		for _, st := range snap.Collectors {
			e.droppedTotal[st.Name] += st.DroppedReadings
		}
		e.mu.Unlock()
		return snap, nil
	})

	e.mu.Lock()
	drops := e.copyDropsLocked()
	e.mu.Unlock()

	return v.(*model.Snapshot), drops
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

	// Run independent collectors concurrently into isolated partial snapshots,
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

		st := model.CollectorStats{
			Name:            c.Name(),
			Duration:        dur,
			Success:         err == nil,
			DroppedReadings: dropped,
		}
		if err != nil {
			st.Error = err.Error()
			e.logger.Warn("collector failed", "collector", c.Name(), "duration", dur, "error", err)
		} else {
			e.logger.Debug("collector succeeded", "collector", c.Name(), "duration", dur, "dropped", dropped)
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
		runOne(idx, e.collectors[idx])
	}
	wg.Wait()

	// Sample self observability last so Mach port / RSS reflect post-scrape steady state.
	if selfIdx >= 0 {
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
		snap.Fans = append(snap.Fans, p.Fans...)
		if p.FanForce != nil {
			snap.FanForce = p.FanForce
		}
		if p.Thermal.Available {
			snap.Thermal = p.Thermal
		}
		snap.GPUs = append(snap.GPUs, p.GPUs...)
		if p.Battery.Present {
			snap.Battery = p.Battery
		}
		snap.Storage = append(snap.Storage, p.Storage...)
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
