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
