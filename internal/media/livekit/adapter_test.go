package livekit

import (
	"testing"

	lk "github.com/livekit/protocol/livekit"
	"github.com/luminyra/parley/internal/media"
)

func TestObservedGuestAccess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*lk.ParticipantInfo)
		want   media.GuestAccess
	}{
		{"ordinary", func(*lk.ParticipantInfo) {}, media.CameraAndMicrophone},
		{"muted", func(p *lk.ParticipantInfo) { p.Permission = permissions(true) }, media.CameraOnly},
		{"order independent", func(p *lk.ParticipantInfo) {
			p.Permission.CanPublishSources = []lk.TrackSource{lk.TrackSource_MICROPHONE, lk.TrackSource_CAMERA}
		}, media.CameraAndMicrophone},
		{"extra publish source", func(p *lk.ParticipantInfo) {
			p.Permission.CanPublishSources = append(p.Permission.CanPublishSources, lk.TrackSource_SCREEN_SHARE)
		}, media.OtherAccess},
		{"mutable metadata", func(p *lk.ParticipantInfo) { p.Permission.CanUpdateMetadata = true }, media.OtherAccess},
		{"wrong role", func(p *lk.ParticipantInfo) { p.Attributes["role"] = "host" }, media.OtherAccess},
		{"missing permissions", func(p *lk.ParticipantInfo) { p.Permission = nil }, media.OtherAccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &lk.ParticipantInfo{Attributes: map[string]string{"role": "guest"}, Permission: permissions(false)}
			tc.change(p)
			if got := profile(p); got != tc.want {
				t.Fatalf("profile=%v, want %v", got, tc.want)
			}
		})
	}
}
