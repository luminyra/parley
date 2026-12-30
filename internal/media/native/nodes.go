package native

import (
	"cmp"
	"errors"
	"regexp"
	"strings"
)

// defaultNode is the node at PARLEY_RTC_ADMIN_URL.
const defaultNode = "default"

var nodeName = regexp.MustCompile("^[a-z][a-z0-9_-]{0,62}$")

// Config lists the nodes as the PARLEY_RTC_* variables give them.
type Config struct {
	AdminURL, Key string
	Nodes         string // name=URL,... with a leading - on nodes that take no new rooms
	NodeKeys      string // name=key,... for nodes that do not use Key
	// AllowPublicHTTP permits plain HTTP to public addresses.
	AllowPublicHTTP bool
}

// NewCluster returns a client for every configured node, and the names of those
// that take new rooms. Only configured URLs receive credentials. A draining node
// still accepts existing sessions.
func NewCluster(cfg Config) (*Client, []string, error) {
	keys, err := nodeKeys(cfg.NodeKeys)
	if err != nil {
		return nil, nil, err
	}
	client := &Client{nodes: make(map[string]*node)}
	add := func(name, address string) error {
		n, err := newNode(name, address, cmp.Or(keys[name], cfg.Key), cfg.AllowPublicHTTP)
		if err != nil {
			return err
		}
		client.nodes[name] = n
		delete(keys, name)
		return nil
	}
	if err := add(defaultNode, cfg.AdminURL); err != nil {
		return nil, nil, err
	}
	invalid := errors.New("invalid PARLEY_RTC_NODES configuration")
	var active []string
	if cfg.Nodes == "" {
		active = []string{defaultNode}
	} else {
		for entry := range strings.SplitSeq(cfg.Nodes, ",") {
			name, address, ok := strings.Cut(strings.TrimSpace(entry), "=")
			name, draining := strings.CutPrefix(name, "-")
			if !ok || !nodeName.MatchString(name) || client.nodes[name] != nil {
				return nil, nil, invalid
			}
			if err := add(name, address); errors.Is(err, errPublicHTTP) {
				return nil, nil, err
			} else if err != nil {
				return nil, nil, invalid
			}
			if !draining {
				active = append(active, name)
			}
		}
	}
	if len(active) == 0 {
		return nil, nil, invalid
	}
	if len(keys) > 0 {
		return nil, nil, errors.New("PARLEY_RTC_NODE_KEYS names a node that is not configured")
	}
	return client, active, nil
}

func nodeKeys(list string) (map[string]string, error) {
	keys := make(map[string]string)
	if list == "" {
		return keys, nil
	}
	for entry := range strings.SplitSeq(list, ",") {
		name, key, ok := strings.Cut(strings.TrimSpace(entry), "=")
		if !ok || !nodeName.MatchString(name) || len(key) < 32 || keys[name] != "" {
			return nil, errors.New("PARLEY_RTC_NODE_KEYS must list name=key pairs, each node once with a key of at least 32 bytes")
		}
		keys[name] = key
	}
	return keys, nil
}
