package meetings

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
)

const (
	nodeCheckPeriod = 5 * time.Second
	moveBatch       = 100
)

func (c *Commands) nodes() []string {
	if len(c.Nodes) == 0 {
		return []string{"default"}
	}
	return c.Nodes
}

// CheckNodes asks every node how it is and records the answer. The rooms of a
// node that has failed every check for LostAfter move to other nodes.
func (c *Commands) CheckNodes(ctx context.Context) error {
	if c.Media == nil {
		return nil
	}
	nodes, err := c.Store.NodesInUse(ctx)
	if err != nil {
		return err
	}
	nodes = append(nodes, c.nodes()...)
	slices.Sort(nodes)
	nodes = slices.Compact(nodes)
	errs := make([]error, len(nodes))
	var wg sync.WaitGroup
	for i, node := range nodes {
		wg.Go(func() { errs[i] = c.checkNode(ctx, node) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (c *Commands) checkNode(ctx context.Context, node string) error {
	status, err := c.Media.Status(ctx, node)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		if err := c.Store.RecordNodeStatus(ctx, node, &status); err != nil || !status.Draining || c.LostAfter <= 0 {
			return err
		}
		// Rooms in use come first and must not hide the rest.
		return c.vacate(ctx, node, status.Rooms+moveBatch)
	}
	if err := c.Store.RecordNodeStatus(ctx, node, nil); err != nil || c.LostAfter <= 0 {
		return err
	}
	lost, err := c.Store.IsNodeLost(ctx, node, c.LostAfter)
	if err != nil || !lost {
		return err
	}
	return c.moveRooms(ctx, node)
}

// moveRooms reassigns the open rooms of a lost node, as far as others have space.
func (c *Commands) moveRooms(ctx context.Context, node string) error {
	if !c.hasOther(node) {
		return nil
	}
	jobs, err := c.Store.OpenSessionsOn(ctx, node, moveBatch)
	if err != nil {
		return err
	}
	moved := 0
	for _, j := range jobs {
		err := c.withSession(ctx, j.AppID, j.SessionID, func(ctx context.Context, ss meeting.Session) error {
			if ss.Closed || ss.Node != node {
				return nil
			}
			// The node may have answered another replica since.
			if lost, err := c.Store.IsNodeLost(ctx, node, c.LostAfter); err != nil || !lost {
				return err
			}
			if err := c.move(ctx, ss); err != nil {
				return err
			}
			moved++
			return nil
		})
		if err != nil && !errors.Is(err, meeting.ErrNoCapacity) {
			return err
		}
	}
	if len(jobs) > 0 {
		slog.Warn("RTC node lost, rooms moved", "node", node, "moved", moved, "remaining", len(jobs)-moved)
	}
	return nil
}

func (c *Commands) hasOther(node string) bool {
	return slices.ContainsFunc(c.nodes(), func(other string) bool { return other != node })
}

func (c *Commands) move(ctx context.Context, ss meeting.Session) error {
	target, err := c.Store.PlaceRoom(ctx, c.nodes(), ss.Capacity, &ss)
	if err != nil {
		return err
	}
	return c.Store.MoveSession(ctx, ss, target)
}

// vacate reassigns the open rooms that nobody uses on a node that is about to
// stop. It takes no new rooms, so one that it does not hold cannot come back.
func (c *Commands) vacate(ctx context.Context, node string, limit int) error {
	if !c.hasOther(node) {
		return nil
	}
	jobs, err := c.Store.OpenSessionsOn(ctx, node, limit)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		var room media.Room
		err := c.withSession(ctx, j.AppID, j.SessionID, func(_ context.Context, ss meeting.Session) error {
			if !ss.Closed && ss.Node == node {
				room = mediaRoom(ss)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if room.SessionID == "" {
			continue
		}
		if snap, err := c.Media.Snapshot(ctx, room); err != nil {
			return err
		} else if snap.Exists {
			continue
		}
		err = c.withSession(ctx, j.AppID, j.SessionID, func(ctx context.Context, ss meeting.Session) error {
			if ss.Closed || mediaRoom(ss) != room {
				return nil
			}
			return c.move(ctx, ss)
		})
		if err != nil && !errors.Is(err, meeting.ErrNoCapacity) {
			return err
		}
	}
	return nil
}

// WatchNodes checks the nodes until ctx ends.
func (c *Commands) WatchNodes(ctx context.Context) {
	timer := time.NewTicker(nodeCheckPeriod)
	defer timer.Stop()
	for ctx.Err() == nil {
		if err := c.CheckNodes(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("media worker incomplete", "task", "node checks", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}
}
