package admin

import "time"

type DailyUsage struct {
	Day         string `json:"day"`
	Sessions    int64  `json:"sessionsCreated"`
	Connections int64  `json:"observedConnections"`
	Seconds     int64  `json:"observedParticipantSeconds"`
}

type AdminSessionSummary struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Created  time.Time `json:"createdAt"`
	Capacity int       `json:"capacity"`
	Status   string    `json:"status"`
}

type AdminOverview struct {
	Usage        DailyUsage            `json:"usage"`
	Sessions     []AdminSessionSummary `json:"sessions"`
	MaxOpen      int                   `json:"maxOpen"`
	OpenSessions int                   `json:"openSessions"`
}

type RoomRecord struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Created  time.Time  `json:"createdAt"`
	Expires  time.Time  `json:"expiresAt"`
	Ended    *time.Time `json:"endedAt"`
	Capacity int        `json:"capacity"`
	Kind     string     `json:"kind"`
	Status   string     `json:"status"`
	RTCNode  string     `json:"rtcNode"`
}

type AdminSessionsPage struct {
	Sessions []RoomRecord `json:"sessions"`
	Next     string       `json:"next"`
}

type RoomPerson struct {
	Identity string `json:"identity"`
	Owner    bool   `json:"owner"`
	UserID   string `json:"userId"`
}

type AdminConnection struct {
	Subscriptions []Subscription    `json:"subscriptions,omitempty"`
	Identity      string            `json:"identity"`
	Published     *PublishedSources `json:"published"`
}

type AdminPresenceSnapshot struct {
	ObservedAt  time.Time         `json:"observedAt"`
	Exists      bool              `json:"exists"`
	Connections []AdminConnection `json:"connections"`
}

type PublishedSources struct {
	Microphone bool `json:"microphone"`
	Camera     bool `json:"camera"`
	Screen     bool `json:"screen"`
}

type FirstMedia struct {
	ElapsedMS int    `json:"elapsedMs"`
	Path      string `json:"path"`
}

type Subscription struct {
	Layer     string      `json:"layer,omitempty"`
	Publisher string      `json:"publisher"`
	Source    string      `json:"source"`
	Connected bool        `json:"connected"`
	First     *FirstMedia `json:"first,omitempty"`
}

// AppSettings are the limits of an app's rooms. Update them with the Revision
// that was read.
type AppSettings struct {
	// MaxParticipants bounds the capacity of new rooms, the host included.
	MaxParticipants int `json:"maxParticipants"`
	// MaxInvitations bounds the invitations a room makes in total.
	MaxInvitations int   `json:"maxInvitations"`
	Revision       int64 `json:"revision"`
}

type Range struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

type SettingsRanges struct {
	MaxParticipants Range `json:"maxParticipants"`
	MaxInvitations  Range `json:"maxInvitations"`
}

// SettingsChange is one change of the settings. Actor is a Ward user ID.
type SettingsChange struct {
	Revision           int64     `json:"revision"`
	ChangedAt          time.Time `json:"changedAt"`
	Actor              string    `json:"actor"`
	OldMaxParticipants int       `json:"oldMaxParticipants"`
	NewMaxParticipants int       `json:"newMaxParticipants"`
	OldMaxInvitations  int       `json:"oldMaxInvitations"`
	NewMaxInvitations  int       `json:"newMaxInvitations"`
	// Via is the MCP client through which an AI made the change for the
	// operator. It is empty for a change made in the console.
	Via string `json:"via"`
}

type SettingsPage struct {
	Settings  AppSettings      `json:"settings"`
	Ranges    SettingsRanges   `json:"ranges"`
	Changes   []SettingsChange `json:"changes"` // the latest, newest first
	CanChange bool             `json:"canChange"`
}
