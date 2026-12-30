package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
)

// CleanupSessionCmd closes one ended or moved room on its media node.
type CleanupSessionCmd struct {
	Job meeting.CleanupJob
}

type cleanupSessionHandler struct{ c *Commands }

func (h cleanupSessionHandler) Handle(ctx context.Context, in CleanupSessionCmd) (struct{}, error) {
	return struct{}{}, h.c.closeRoom(ctx, in.Job)
}

// closeRoom closes an ended or moved room and completes the attempt. A failed attempt is
// retried when its lease runs out.
func (c *Commands) closeRoom(ctx context.Context, job meeting.CleanupJob) error {
	if c.Media == nil {
		return meeting.ErrMediaUnavailable
	}
	room := media.Room{SessionID: job.SessionID, Node: job.Node, Epoch: job.Epoch, Managed: job.Managed}
	closeRoom, complete := c.Media.Close, c.Store.CompleteSessionCleanup
	if job.Moved {
		closeRoom, complete = c.Media.Leave, c.Store.CompleteMovedRoom
	}
	if closeRoom(ctx, room) != nil {
		return meeting.ErrMediaUnavailable
	}
	return complete(ctx, job)
}

// CleanupSession runs the CleanupSession command.
func (c *Commands) CleanupSession(ctx context.Context, job meeting.CleanupJob) error {
	_, err := c.init().cleanupSession.Handle(ctx, CleanupSessionCmd{Job: job})
	return err
}
