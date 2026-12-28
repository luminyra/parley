package main

import "testing"

func TestSubscriptionLayout(t *testing.T) {
	for client := 0; client < n; client++ {
		large, small := 0, 0
		for publisher := 0; publisher < 11; publisher++ {
			if !wants(client, publisher) {
				continue
			}
			if client == publisher {
				t.Fatalf("client %d subscribes to itself", client)
			}
			if publisher < 2 {
				large++
			} else {
				small++
			}
		}
		if large != 1 || small != 8 {
			t.Fatalf("client %d subscribes to %d large and %d small tracks", client, large, small)
		}
	}
}
