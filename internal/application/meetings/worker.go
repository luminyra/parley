package meetings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/luminyra/parley/internal/domain/meeting"
)

const (
	// nodeWorkers bounds the media calls one task has in flight on one node.
	nodeWorkers = 8
	jobTimeout  = 6 * time.Second
)

// NodeTask is background work divided by RTC node. Each node has its own lane:
// a slow or lost node delays neither the claims nor the calls of the others.
type NodeTask struct {
	Name   string
	Period time.Duration
	kind   meeting.WorkKind
	c      *Commands
	before func(context.Context) error
	run    func(ctx context.Context, node string) error
}

// NodeTasks returns the background tasks of the control plane.
func (c *Commands) NodeTasks() []NodeTask {
	return []NodeTask{
		{Name: "room checks", Period: 2 * time.Second, kind: meeting.WorkRoomChecks, c: c, run: func(ctx context.Context, node string) error {
			return drainNode(ctx, func(ctx context.Context) ([]meeting.ReconcileJob, error) {
				return c.Store.ClaimSessionChecks(ctx, node, nodeWorkers)
			}, func(ctx context.Context, j meeting.ReconcileJob) error {
				return inSession(j.SessionID, c.ReconcileSession(ctx, j.AppID, j.SessionID))
			})
		}},
		{Name: "guest controls", Period: time.Second, kind: meeting.WorkGuestControls, c: c, run: func(ctx context.Context, node string) error {
			return drainNode(ctx, func(ctx context.Context) ([]meeting.ReconcileJob, error) {
				return c.Store.ClaimGuestControls(ctx, node, nodeWorkers)
			}, func(ctx context.Context, j meeting.ReconcileJob) error {
				return inSession(j.SessionID, c.ApplyGuestControl(ctx, j.AppID, j.SessionID, j.TargetID))
			})
		}},
		{Name: "member controls", Period: time.Second, kind: meeting.WorkMemberControls, c: c, run: func(ctx context.Context, node string) error {
			return drainNode(ctx, func(ctx context.Context) ([]meeting.ReconcileJob, error) {
				return c.Store.ClaimMemberControls(ctx, node, nodeWorkers)
			}, func(ctx context.Context, j meeting.ReconcileJob) error {
				return inSession(j.SessionID, c.ApplyMemberDisconnect(ctx, j.AppID, j.SessionID, j.TargetID))
			})
		}},
		{Name: "room cleanup", Period: 5 * time.Second, kind: meeting.WorkCleanup, c: c, before: c.Store.ExpireOverdueSessions, run: func(ctx context.Context, node string) error {
			return drainNode(ctx, func(ctx context.Context) ([]meeting.CleanupJob, error) {
				return c.Store.ClaimSessionCleanups(ctx, node, nodeWorkers)
			}, func(ctx context.Context, j meeting.CleanupJob) error {
				return inSession(j.SessionID, c.CleanupSession(ctx, j))
			})
		}},
		{Name: "moved rooms", Period: 5 * time.Second, kind: meeting.WorkMovedRooms, c: c, before: c.Store.ExpireMovedRooms, run: func(ctx context.Context, node string) error {
			return drainNode(ctx, func(ctx context.Context) ([]meeting.CleanupJob, error) {
				return c.Store.ClaimMovedRooms(ctx, node, nodeWorkers)
			}, func(ctx context.Context, j meeting.CleanupJob) error {
				return inSession(j.SessionID, c.CleanupSession(ctx, j))
			})
		}},
	}
}

func inSession(id string, err error) error {
	if err != nil {
		return fmt.Errorf("session %s: %w", id, err)
	}
	return nil
}

// drainNode claims only what it can start at once, so a claim never expires in a
// queue. It stops when the node has no more due work or a whole round failed.
func drainNode[T any](ctx context.Context, claim func(context.Context) ([]T, error), do func(context.Context, T) error) error {
	var first error
	for ctx.Err() == nil {
		jobs, err := claim(ctx)
		if err != nil {
			return errors.Join(first, err)
		}
		errs := make([]error, len(jobs))
		var wg sync.WaitGroup
		for i, job := range jobs {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(ctx, jobTimeout)
				defer cancel()
				errs[i] = do(ctx, job)
			})
		}
		wg.Wait()
		failed := 0
		for _, err := range errs {
			if err != nil {
				failed++
				if first == nil {
					first = err
				}
			}
		}
		if len(jobs) < nodeWorkers || failed == len(jobs) {
			return first
		}
	}
	return errors.Join(first, ctx.Err())
}

// errNodeNotReady reports a pass skipped because the node is failing.
var errNodeNotReady = errors.New("RTC node not ready")

// serve runs one pass on a node. Jobs of a failing node are not claimed at all,
// so they keep their place instead of using up attempts.
func (t NodeTask) serve(ctx context.Context, node string) error {
	if health, ok := t.c.Media.(NodeHealth); ok {
		if err := health.Ready(ctx, node); err != nil {
			return fmt.Errorf("%w: %s", errNodeNotReady, node)
		}
	}
	return t.run(ctx, node)
}

// nodes lists the nodes with due work.
func (t NodeTask) nodes(ctx context.Context) ([]string, error) {
	if t.before != nil {
		if err := t.before(ctx); err != nil {
			return nil, err
		}
	}
	return t.c.Store.NodesWithWork(ctx, t.kind)
}

// RunOnce serves every node with due work and waits for all of them.
func (t NodeTask) RunOnce(ctx context.Context) error {
	nodes, err := t.nodes(ctx)
	if err != nil {
		return err
	}
	errs := make([]error, len(nodes))
	var wg sync.WaitGroup
	for i, node := range nodes {
		wg.Go(func() { errs[i] = t.serve(ctx, node) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Run serves the nodes until ctx ends. A node still busy with an earlier pass is
// left alone; the others start on time.
func (t NodeTask) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	var mu sync.Mutex
	busy := make(map[string]bool)
	timer := time.NewTicker(t.Period)
	defer timer.Stop()
	for ctx.Err() == nil {
		nodes, err := t.nodes(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("media worker incomplete", "task", t.Name, "error", err)
		}
		for _, node := range nodes {
			mu.Lock()
			skip := busy[node]
			busy[node] = true
			mu.Unlock()
			if skip {
				continue
			}
			wg.Go(func() {
				// The media client logs when a node starts and stops failing.
				if err := t.serve(ctx, node); err != nil && ctx.Err() == nil && !errors.Is(err, errNodeNotReady) {
					slog.Warn("media worker incomplete", "task", t.Name, "node", node, "error", err)
				}
				mu.Lock()
				delete(busy, node)
				mu.Unlock()
			})
		}
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}
}

// Reconcile runs one pass of room checks, guest controls, and member controls.
func (c *Commands) Reconcile(ctx context.Context) error {
	var errs []error
	for _, t := range c.NodeTasks() {
		if !t.cleans() {
			errs = append(errs, t.RunOnce(ctx))
		}
	}
	return errors.Join(errs...)
}

func (t NodeTask) cleans() bool {
	return t.kind == meeting.WorkCleanup || t.kind == meeting.WorkMovedRooms
}

// Cleanup expires overdue sessions and runs one pass of closing the rooms that
// have ended or moved.
func (c *Commands) Cleanup(ctx context.Context) error {
	var errs []error
	for _, t := range c.NodeTasks() {
		if t.cleans() {
			errs = append(errs, t.RunOnce(ctx))
		}
	}
	return errors.Join(errs...)
}
