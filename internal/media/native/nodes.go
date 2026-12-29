package native

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/luminyra/parley/internal/media"
)

var nodeName = regexp.MustCompile("^[a-z][a-z0-9_-]{0,62}$")

// NewCluster pins every operation to the room's persisted alias. Only configured
// URLs receive credentials. A draining node still accepts existing sessions.
func NewCluster(base, key, nodes string, lookup func(context.Context, string) (string, error)) (*Client, []string, error) {
	client, err := New(base, key)
	if err != nil {
		return nil, nil, err
	}
	invalid := errors.New("invalid PARLEY_RTC_NODES configuration")
	if lookup == nil {
		return nil, nil, invalid
	}
	endpoints := map[string]string{"default": client.base}
	var active []string
	if nodes == "" {
		active = []string{"default"}
	} else {
		for entry := range strings.SplitSeq(nodes, ",") {
			name, address, ok := strings.Cut(strings.TrimSpace(entry), "=")
			name, draining := strings.CutPrefix(name, "-")
			if !ok || !nodeName.MatchString(name) || endpoints[name] != "" {
				return nil, nil, invalid
			}
			node, err := New(address, key)
			if err != nil {
				return nil, nil, invalid
			}
			endpoints[name] = node.base
			if !draining {
				active = append(active, name)
			}
		}
	}
	if len(active) == 0 {
		return nil, nil, invalid
	}
	client.resolve = func(ctx context.Context, id string) (string, error) {
		name, err := lookup(ctx, id)
		if err != nil || endpoints[name] == "" {
			return "", media.ErrUnavailable
		}
		return endpoints[name], nil
	}
	return client, active, nil
}
