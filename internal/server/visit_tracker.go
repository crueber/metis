package server

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/store"
)

const (
	defaultVisitBatchSize     = 128
	defaultVisitFlushInterval = 5 * time.Second
)

type visitKey struct {
	userID string
	pageID string
}

// visitTracker coalesces recent page visits in memory by (userID, pageID)
// and flushes them in batches to SQLite off the page GET path.
type visitTracker struct {
	flushFn  func(context.Context, []store.PageVisit) error
	logger   *slog.Logger
	maxBatch int
	interval time.Duration

	writeMu sync.Mutex
	mu      sync.Mutex
	pending map[visitKey]store.PageVisit

	flushing bool
	started  bool
	closed   bool
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

func newVisitTracker(flushFn func(context.Context, []store.PageVisit) error, logger *slog.Logger) *visitTracker {
	return &visitTracker{
		flushFn:  flushFn,
		logger:   logger,
		maxBatch: defaultVisitBatchSize,
		interval: defaultVisitFlushInterval,
		pending:  make(map[visitKey]store.PageVisit),
	}
}

// Record queues a page visit in O(1) memory, keeping the newest VisitedAt per (userID, pageID).
// When the pending buffer reaches maxBatch, an async flush is triggered.
func (vt *visitTracker) Record(v store.PageVisit) {
	if vt == nil || v.UserID == "" || v.PageID == "" || v.WorkspaceID == "" {
		return
	}

	key := visitKey{userID: v.UserID, pageID: v.PageID}
	vt.mu.Lock()
	if vt.closed {
		vt.mu.Unlock()
		return
	}
	if cur, ok := vt.pending[key]; !ok || !v.VisitedAt.Before(cur.VisitedAt) {
		vt.pending[key] = v
	}
	shouldFlush := vt.maxBatch > 0 && len(vt.pending) >= vt.maxBatch && !vt.flushing
	if shouldFlush {
		vt.flushing = true
		vt.wg.Add(1)
	}
	vt.mu.Unlock()

	if shouldFlush {
		go func() {
			defer vt.wg.Done()
			defer func() {
				vt.mu.Lock()
				vt.flushing = false
				vt.mu.Unlock()
			}()
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := vt.Flush(fctx); err != nil && !errors.Is(err, context.Canceled) && vt.logger != nil {
				vt.logger.Warn("async page visit flush failed", "error", err)
			}
		}()
	}
}

// Flush atomically drains all pending page visits and writes them via flushFn.
// On error, entries are re-queued without overwriting any newer visits recorded concurrently.
func (vt *visitTracker) Flush(ctx context.Context) error {
	if vt == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	vt.writeMu.Lock()
	defer vt.writeMu.Unlock()

	vt.mu.Lock()
	if len(vt.pending) == 0 {
		vt.mu.Unlock()
		return nil
	}
	batch := make([]store.PageVisit, 0, len(vt.pending))
	for _, v := range vt.pending {
		batch = append(batch, v)
	}
	clear(vt.pending)
	vt.mu.Unlock()

	if vt.flushFn == nil {
		return nil
	}
	if err := vt.flushFn(ctx, batch); err != nil {
		vt.requeue(batch)
		return err
	}
	return nil
}

// FlushUser drains and persists only the specified user's pending visits.
// Returns immediately with zero DB writes when the user has no pending entries.
func (vt *visitTracker) FlushUser(ctx context.Context, userID string) error {
	if vt == nil || userID == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	vt.writeMu.Lock()
	defer vt.writeMu.Unlock()

	vt.mu.Lock()
	if len(vt.pending) == 0 {
		vt.mu.Unlock()
		return nil
	}
	var batch []store.PageVisit
	for k, v := range vt.pending {
		if k.userID == userID {
			batch = append(batch, v)
			delete(vt.pending, k)
		}
	}
	vt.mu.Unlock()

	if len(batch) == 0 || vt.flushFn == nil {
		return nil
	}
	if err := vt.flushFn(ctx, batch); err != nil {
		vt.requeue(batch)
		return err
	}
	return nil
}

func (vt *visitTracker) requeue(batch []store.PageVisit) {
	if len(batch) == 0 {
		return
	}
	vt.mu.Lock()
	defer vt.mu.Unlock()
	for _, v := range batch {
		key := visitKey{userID: v.UserID, pageID: v.PageID}
		if cur, ok := vt.pending[key]; !ok || v.VisitedAt.After(cur.VisitedAt) {
			vt.pending[key] = v
		}
	}
}

// Start launches the periodic background flush ticker until ctx is canceled or Close is called.
func (vt *visitTracker) Start(ctx context.Context) {
	if vt == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	vt.mu.Lock()
	if vt.started || vt.closed {
		vt.mu.Unlock()
		return
	}
	vt.started = true
	stopCh := make(chan struct{})
	vt.stopCh = stopCh
	interval := vt.interval
	if interval <= 0 {
		interval = defaultVisitFlushInterval
	}
	vt.wg.Add(1)
	vt.mu.Unlock()

	go func() {
		defer vt.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case <-ticker.C:
				fctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				err := vt.Flush(fctx)
				cancel()
				if err != nil && !errors.Is(err, context.Canceled) && vt.logger != nil {
					vt.logger.Warn("periodic page visit flush failed", "error", err)
				}
			}
		}
	}()
}

// Close stops background flushing, waits for in-flight flushes, and drains remaining entries.
func (vt *visitTracker) Close(ctx context.Context) error {
	if vt == nil {
		return nil
	}

	vt.mu.Lock()
	if !vt.closed {
		vt.closed = true
		if vt.stopCh != nil {
			close(vt.stopCh)
		}
	}
	vt.mu.Unlock()

	vt.wg.Wait()
	return vt.Flush(ctx)
}
