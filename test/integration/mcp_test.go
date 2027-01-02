package integration

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/meeting"
)

// toolResult is what a tool answers.
type toolResult struct {
	Structured map[string]any `json:"structuredContent"`
	Content    []struct {
		Text string `json:"text"`
	} `json:"content"`
	IsError bool `json:"isError"`
}

// mcp sends a JSON-RPC request to the console's MCP endpoint, as deck-mcp does,
// and decodes its result into out. It returns the HTTP status and the body.
func mcp(t *testing.T, api http.Handler, token, method string, params, out any) (int, string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, meeting.MCPPath, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", "2025-11-25")
	r.Header.Set("User-Agent", "deck-mcp (an-assistant)")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	api.ServeHTTP(w, r)
	if w.Code == http.StatusOK && out != nil {
		answer := struct {
			Result any `json:"result"`
			Error  any `json:"error"`
		}{Result: out}
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || answer.Error != nil {
			t.Fatalf("%s: %v: %s", method, err, w.Body)
		}
	}
	return w.Code, w.Body.String()
}

// An AI that signed in as an operator does what the operator may, and the
// records of its changes name the operator and say that it was an AI.
func TestConsoleMCP(t *testing.T) {
	var logs bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })

	f := setup(t)
	app, user, fresh := uuid.NewString(), uuid.NewString(), uuid.NewString()
	key, err := f.s.AddApp(t.Context(), app)
	if err != nil {
		t.Fatal(err)
	}
	sid := f.post("/v1/backend/meetings", key, `{"title":"moderation","ownerId":"host","capacity":2,"requestId":"1"}`, 200)["sessionId"].(string)
	issuer, token := adminSigner(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/apps/"+app+"/users/"+user || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"userId": user})
	}))
	api, err := f.s.AdminHandler(issuer, "deck", []string{app, fresh})
	if err != nil {
		t.Fatal(err)
	}

	// Whoever the console refuses is refused before anything is listed.
	for name, c := range map[string]struct {
		token string
		code  int
		want  string
	}{
		"no token":    {"", http.StatusUnauthorized, "PARLEY_UNAUTHENTICATED"},
		"app's key":   {key, http.StatusUnauthorized, "PARLEY_UNAUTHENTICATED"},
		"other app":   {token("olive", "elsewhere", "parley_admin"), http.StatusUnauthorized, "PARLEY_UNAUTHENTICATED"},
		"no role":     {token("nora", "deck"), http.StatusForbidden, "PARLEY_FORBIDDEN"},
		"other roles": {token("nora", "deck", "parley_settings"), http.StatusForbidden, "PARLEY_FORBIDDEN"},
	} {
		for _, method := range []string{"initialize", "tools/list", "tools/call"} {
			if code, body := mcp(t, api, c.token, method, map[string]any{"name": "get_operator"}, nil); code != c.code || !strings.Contains(body, c.want) {
				t.Errorf("%s, %s: %d %s", name, method, code, body)
			}
		}
	}

	reader := token("rita", "deck", "parley_admin")
	writer := token("olive", "deck", "parley_admin", "parley_enroll", "parley_settings", "parley_link_users")
	called := map[string]bool{}
	tool := func(token, name string, args map[string]any, refusal string) map[string]any {
		t.Helper()
		var out toolResult
		if code, body := mcp(t, api, token, "tools/call", map[string]any{"name": name, "arguments": args}, &out); code != http.StatusOK || len(out.Content) == 0 {
			t.Fatalf("%s: %d %s", name, code, body)
		}
		if out.IsError != (refusal != "") || refusal != "" && !strings.Contains(out.Content[0].Text, refusal) {
			t.Fatalf("%s %v: want refusal %q: %+v", name, args, refusal, out)
		}
		called[name] = called[name] || refusal == ""
		return out.Structured
	}
	ofApp, ofSession := map[string]any{"app_id": app}, map[string]any{"app_id": app, "sid": sid}

	if got := tool(reader, "get_operator", nil, ""); len(got["apps"].([]any)) != 1 || got["can_enroll"] != nil {
		t.Error(got)
	}
	if got := tool(reader, "get_overview", ofApp, ""); got["openSessions"] != 1.0 {
		t.Error(got)
	}
	tool(reader, "get_overview", map[string]any{"app_id": "foreign"}, "PARLEY_FORBIDDEN")
	tool(reader, "get_overview", map[string]any{"app_id": app, "day": "2026-12-31"}, "day")
	if got := tool(reader, "list_sessions", map[string]any{"app_id": app, "kind": "guest", "status": "open", "q": "MODER"}, ""); got["sessions"].([]any)[0].(map[string]any)["id"] != sid {
		t.Error(got)
	}
	if got := tool(reader, "get_session_presence", ofSession, ""); got["connections"] == nil {
		t.Error(got)
	}

	// The limits, and who changed them.
	change := map[string]any{"app_id": app, "maxParticipants": 10, "maxInvitations": 2, "revision": 1}
	tool(reader, "update_settings", change, "PARLEY_FORBIDDEN")
	if got := tool(writer, "update_settings", change, ""); got["revision"] != 2.0 {
		t.Error(got)
	}
	tool(writer, "update_settings", change, "PARLEY_CONFLICT")
	const via = "mcp deck-mcp (an-assistant)"
	page := tool(reader, "get_settings", ofApp, "")
	if got := page["changes"].([]any)[0].(map[string]any); got["actor"] != "olive" || got["via"] != via || got["newMaxParticipants"] != 10.0 {
		t.Error(page)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/admin/settings?app_id="+app, strings.NewReader(`{"maxParticipants":20,"maxInvitations":2,"revision":2}`))
	r.Header.Set("Authorization", "Bearer "+writer)
	r.Header.Set("User-Agent", "Mozilla/5.0")
	w := httptest.NewRecorder()
	if api.ServeHTTP(w, r); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	if got := tool(reader, "get_settings", ofApp, "")["changes"].([]any)[0].(map[string]any); got["newMaxParticipants"] != 20.0 || got["via"] != nil {
		t.Error("a change in the console:", got)
	}

	// Enrollment, whose key is returned once.
	if got := tool(writer, "get_enrollment", map[string]any{"app_id": fresh}, ""); got["enabled"] != false || got["can_enroll"] != true {
		t.Error(got)
	}
	tool(reader, "enroll_app", map[string]any{"app_id": fresh}, "PARLEY_FORBIDDEN")
	issued, _ := tool(writer, "enroll_app", map[string]any{"app_id": fresh}, "")["backend_key"].(string)
	if !strings.HasPrefix(issued, "parley_sk_") {
		t.Error("no key")
	}
	if got := tool(writer, "enroll_app", map[string]any{"app_id": fresh}, ""); got["backend_key"] != nil || got["enabled"] != true {
		t.Error("enrolled twice")
	}

	// Who a participant is.
	link := map[string]any{"app_id": app, "sid": sid, "identity": "host", "userId": user}
	tool(reader, "link_user", link, "PARLEY_FORBIDDEN")
	tool(writer, "link_user", map[string]any{"app_id": app, "sid": sid, "identity": "host", "userId": uuid.NewString()}, "PARLEY_NOT_FOUND")
	tool(writer, "link_user", link, "")
	if got := tool(reader, "list_session_people", map[string]any{"app_id": app, "sid": sid, "offset": 0}, ""); got["people"].([]any)[0].(map[string]any)["userId"] != user {
		t.Error(got)
	}
	theirs := map[string]any{"app_id": app, "user": user}
	if got := tool(reader, "list_user_sessions", theirs, ""); len(got["sessions"].([]any)) != 1 {
		t.Error(got)
	}
	tool(writer, "unlink_user", link, "")
	if got := tool(reader, "list_user_sessions", theirs, ""); len(got["sessions"].([]any)) != 0 {
		t.Error(got)
	}

	// Each tool is declared, and was called above.
	var list struct {
		Tools []struct {
			Name        string `json:"name"`
			Annotations struct {
				ReadOnly    *bool `json:"readOnlyHint"`
				Destructive bool  `json:"destructiveHint"`
			} `json:"annotations"`
		} `json:"tools"`
	}
	if code, body := mcp(t, api, reader, "tools/list", map[string]any{}, &list); code != http.StatusOK || len(list.Tools) != 12 {
		t.Fatalf("%d %s", code, body)
	}
	for _, tool := range list.Tools {
		if !called[tool.Name] || tool.Annotations.ReadOnly == nil || tool.Annotations.Destructive != (tool.Name == "unlink_user") {
			t.Errorf("%+v, called %v", tool, called[tool.Name])
		}
	}

	// The log has every change and where it came from, and nothing that was sent
	// or returned.
	for _, want := range []string{
		`msg="operator change" route="POST /v1/admin/enrollments" operator=olive outcome=success via="` + via + `"`,
		`msg="operator change" route="POST /v1/admin/settings" operator=rita outcome=PARLEY_FORBIDDEN via="` + via + `"`,
		`msg="operator change" route="POST /v1/admin/settings" operator=olive outcome=success via=""`,
		`msg="operator change" route="DELETE /v1/admin/sessions/{sid}/user-links" operator=olive outcome=success via="` + via + `"`,
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("not in the log: %s", want)
		}
	}
	for _, secret := range []string{issued, writer, reader, user, sid} {
		if secret == "" || strings.Contains(logs.String(), secret) {
			t.Error("the log has what was sent or returned")
		}
	}
}
