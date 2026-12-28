package rtc

import (
	"encoding/json"
	"testing"
)

func TestFirstMediaReport(t *testing.T) {
	for _, tc := range []struct {
		ms   int
		path string
	}{{0, "direct"}, {30_000, "relay"}, {1, "unknown"}} {
		n := &Node{}
		pub := &mediaPipe{}
		sub := &mediaPipe{publisher: pub}
		p := &managedPeer{pipes: map[string]*mediaPipe{"sub": sub, "pub": pub}}
		send := func(input string) {
			var m wireMessage
			if err := json.Unmarshal([]byte(input), &m); err != nil {
				t.Fatal(err)
			}
			n.recordFirst(p, "sub", m.First)
		}
		for _, invalid := range []string{
			`{}`, `{"first":{"path":"direct"}}`, `{"first":{"elapsedMs":-1,"path":"unknown"}}`,
			`{"first":{"elapsedMs":30001,"path":"relay"}}`, `{"first":{"elapsedMs":0,"path":"host"}}`,
		} {
			send(invalid)
		}
		f := &firstMediaReport{ElapsedMS: &tc.ms, Path: tc.path}
		n.recordFirst(&managedPeer{}, "sub", f)
		n.recordFirst(p, "pub", f)
		if sub.first != nil || pub.first != nil {
			t.Fatal("accepted invalid or unrelated report")
		}
		n.recordFirst(p, "sub", f)
		send(`{"first":{"elapsedMs":99,"path":"relay"}}`)
		if sub.first == nil || sub.first.ElapsedMS != tc.ms || sub.first.Path != tc.path {
			t.Fatalf("wrong first report: %+v", sub.first)
		}
	}
}
