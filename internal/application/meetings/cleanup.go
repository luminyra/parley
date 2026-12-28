package meetings

import (
	"context"
	"fmt"
	"time"
)

// CleanupSessionsCmd expires overdue sessions and closes ended rooms on the media node.
type CleanupSessionsCmd struct{}

type cleanupSessionsHandler struct{ c *Commands }

func (h cleanupSessionsHandler) Handle(ctx context.Context, _ CleanupSessionsCmd) (struct{}, error) {
	if err := h.c.Store.ExpireOverdueSessions(ctx); err != nil {
		return struct{}{}, err
	}
	ids, err := h.c.Store.UncleanedEndedSessions(ctx, 100)
	if err != nil {
		return struct{}{}, err
	}
	var failed int
	for _, id := range ids {
		if h.c.Media == nil {
			failed++
			continue
		}
		op, cancel := context.WithTimeout(ctx, 4*time.Second)
		err := h.c.Media.Close(op, id)
		cancel()
		if err != nil {
			failed++
			continue
		}
		if err := h.c.Store.MarkSessionCleaned(ctx, id); err != nil {
			return struct{}{}, err
		}
	}
	if failed > 0 {
		return struct{}{}, fmt.Errorf("%d room deletions pending", failed)
	}
	return struct{}{}, nil
}

// Cleanup runs the CleanupSessions command.
func (c *Commands) Cleanup(ctx context.Context) error {
	_, err := c.init().cleanupSessions.Handle(ctx, CleanupSessionsCmd{})
	return err
}
