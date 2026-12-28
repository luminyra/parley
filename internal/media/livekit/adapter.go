// Package livekit adapts Parley's media operations to the self-hosted LiveKit server.
package livekit

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/livekit/protocol/auth"
	lk "github.com/livekit/protocol/livekit"
	"github.com/luminyra/parley/internal/media"
	"github.com/twitchtv/twirp"
)

type Adapter struct {
	key, secret, url string
	rooms            lk.RoomService
}

func New(api, url, key, secret string) *Adapter {
	return &Adapter{key: key, secret: secret, url: url, rooms: lk.NewRoomServiceProtobufClient(api, &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})}
}

const prefix = "p-"

func (a *Adapter) authorize(ctx context.Context, grant auth.VideoGrant) (context.Context, error) {
	tok, e := auth.NewAccessToken(a.key, a.secret).SetValidFor(time.Minute).SetVideoGrant(&grant).ToJWT()
	if e != nil {
		return nil, e
	}
	return twirp.WithHTTPRequestHeaders(ctx, http.Header{"Authorization": {"Bearer " + tok}})
}
func (a *Adapter) roomAdmin(ctx context.Context, room string) (context.Context, error) {
	return a.authorize(ctx, auth.VideoGrant{RoomAdmin: true, RoomList: true, Room: room})
}
func notFound(e error) bool {
	var te twirp.Error
	return errors.As(e, &te) && te.Code() == twirp.NotFound
}
func (a *Adapter) Issue(ctx context.Context, j media.Join) (media.Ticket, error) {
	room := prefix + j.SessionID
	ctx, e := a.authorize(ctx, auth.VideoGrant{RoomCreate: true, Room: room})
	if e != nil {
		return media.Ticket{}, e
	}
	if _, e = a.rooms.CreateRoom(ctx, &lk.CreateRoomRequest{Name: room, MaxParticipants: uint32(j.Capacity)}); e != nil {
		return media.Ticket{}, errors.Join(media.ErrUnavailable, e)
	}
	no, yes := false, true
	sources := []string{"camera"}
	if j.Microphone {
		sources = append(sources, "microphone")
	}
	if j.ScreenShare {
		sources = append(sources, "screen_share", "screen_share_audio")
	}
	tok, e := auth.NewAccessToken(a.key, a.secret).SetValidFor(90 * time.Second).SetIdentity(j.Identity).SetName(j.Name).SetAttributes(map[string]string{"role": j.Role}).SetVideoGrant(&auth.VideoGrant{Room: room, RoomJoin: true, CanSubscribe: &yes, CanPublish: &yes, CanPublishSources: sources, CanPublishData: &no, CanUpdateOwnMetadata: &no}).ToJWT()
	if e != nil {
		return media.Ticket{}, e
	}
	return media.Ticket{URL: a.url, Token: tok, Role: j.Role}, nil
}
func (a *Adapter) Close(ctx context.Context, sid string) error {
	room := prefix + sid
	ctx, e := a.authorize(ctx, auth.VideoGrant{RoomCreate: true, Room: room})
	if e != nil {
		return e
	}
	_, e = a.rooms.DeleteRoom(ctx, &lk.DeleteRoomRequest{Room: room})
	if notFound(e) {
		return nil
	}
	return e
}
func permissions(muted bool) *lk.ParticipantPermission {
	sources := []lk.TrackSource{lk.TrackSource_CAMERA}
	if !muted {
		sources = append(sources, lk.TrackSource_MICROPHONE)
	}
	return &lk.ParticipantPermission{CanSubscribe: true, CanPublish: true, CanPublishSources: sources}
}
func profile(p *lk.ParticipantInfo) media.GuestAccess {
	g := p.Permission
	if p.Attributes["role"] != "guest" || g == nil || !g.CanSubscribe || !g.CanPublish || g.CanPublishData || g.CanUpdateMetadata || !slices.Contains(g.CanPublishSources, lk.TrackSource_CAMERA) {
		return media.OtherAccess
	}
	switch len(g.CanPublishSources) {
	case 1:
		return media.CameraOnly
	case 2:
		if slices.Contains(g.CanPublishSources, lk.TrackSource_MICROPHONE) {
			return media.CameraAndMicrophone
		}
	}
	return media.OtherAccess
}
func (a *Adapter) Snapshot(ctx context.Context, sid string) (media.Snapshot, error) {
	room := prefix + sid
	ctx, e := a.roomAdmin(ctx, room)
	if e != nil {
		return media.Snapshot{}, e
	}
	rs, e := a.rooms.ListRooms(ctx, &lk.ListRoomsRequest{Names: []string{room}})
	if e != nil || len(rs.GetRooms()) == 0 {
		return media.Snapshot{}, e
	}
	ps, e := a.rooms.ListParticipants(ctx, &lk.ListParticipantsRequest{Room: room})
	if e != nil {
		return media.Snapshot{}, e
	}
	out := media.Snapshot{Exists: true}
	for _, p := range ps.Participants {
		if p.GetSid() == "" || p.State == lk.ParticipantInfo_DISCONNECTED {
			continue
		}
		c := media.Connection{ID: p.Sid, Identity: p.Identity, Access: profile(p)}
		if p.JoinedAt > 0 {
			c.JoinedAt = time.Unix(p.JoinedAt, 0)
		}
		out.Connections = append(out.Connections, c)
	}
	return out, nil
}
func (a *Adapter) revoke(ctx context.Context, room, id string) (time.Duration, error) {
	_, e := a.rooms.RemoveParticipant(ctx, &lk.RoomParticipantIdentity{Room: room, Identity: id, RevokeTokenTs: time.Now().Unix() + 1})
	if e != nil {
		return 0, e
	}
	return 2 * time.Second, nil
}
func (a *Adapter) Remove(ctx context.Context, sid, id string) (time.Duration, error) {
	room := prefix + sid
	ctx, e := a.roomAdmin(ctx, room)
	if e != nil {
		return 0, e
	}
	return a.revoke(ctx, room, id)
}
func (a *Adapter) SetGuestMuted(ctx context.Context, sid, id string, muted bool) (time.Duration, error) {
	room := prefix + sid
	ctx, e := a.roomAdmin(ctx, room)
	if e != nil {
		return 0, e
	}
	_, e = a.rooms.UpdateParticipant(ctx, &lk.UpdateParticipantRequest{Room: room, Identity: id, Permission: permissions(muted), Attributes: map[string]string{"role": "guest"}})
	if notFound(e) {
		return a.revoke(ctx, room, id)
	}
	return 0, e
}
