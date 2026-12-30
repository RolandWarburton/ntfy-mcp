package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/RolandWarburton/ntfy-mcp/internal/config"
	"github.com/RolandWarburton/ntfy-mcp/internal/ntfy"
	"github.com/RolandWarburton/ntfy-mcp/internal/sendlog"
)

const secret = "tk_supersecret"

// fakeNtfy behaves like ntfy 2.27.0 where the client depends on it.
type fakeNtfy struct {
	mu       sync.Mutex
	messages []map[string]any
	deleted  []string
	posts    int
	fail     func(w http.ResponseWriter, r *http.Request) bool // answers instead, if it returns true
}

func (f *fakeNtfy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodPost {
		f.posts++
	}
	if f.fail != nil && f.fail(w, r) {
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+secret {
		ntfyError(w, 401, 40101, "unauthorized")
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/":
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		at := time.Now().Unix()
		if d, ok := m["delay"].(string); ok {
			at, _ = strconv.ParseInt(d, 10, 64)
			delete(m, "delay")
		}
		m["id"], m["time"], m["event"] = fmt.Sprintf("msg%09d", len(f.messages)+1), at, "message"
		f.messages = append(f.messages, m)
		json.NewEncoder(w).Encode(m)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/json"):
		topics := strings.Split(strings.Split(r.URL.Path, "/")[1], ",")
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64) // "all" reads as 0
		found := []map[string]any{{"id": "open00000000", "event": "open", "time": int64(0), "topic": topics[0]}}
		for _, m := range f.messages {
			at := m["time"].(int64)
			if slices.Contains(topics, m["topic"].(string)) && at >= since && (at <= time.Now().Unix() || r.URL.Query().Get("sched") == "1") {
				found = append(found, m)
			}
		}
		slices.SortStableFunc(found, func(a, b map[string]any) int { return int(a["time"].(int64) - b["time"].(int64)) })
		for _, m := range found {
			json.NewEncoder(w).Encode(m)
		}
	case r.Method == http.MethodDelete:
		seq := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		f.deleted = append(f.deleted, r.URL.Path)
		f.messages = slices.DeleteFunc(f.messages, func(m map[string]any) bool {
			return (m["id"] == seq || m["sequence_id"] == seq) && m["time"].(int64) > time.Now().Unix()
		})
		fmt.Fprintln(w, `{"id":"del000000000","event":"message_delete"}`)
	default:
		ntfyError(w, 404, 40401, "page not found")
	}
}

func ntfyError(w http.ResponseWriter, status, code int, text string) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"code": code, "http": status, "error": text})
}

func (f *fakeNtfy) add(id, topic, seq, text string, at time.Time) {
	m := map[string]any{"id": id, "topic": topic, "message": text, "time": at.Unix(), "event": "message"}
	if seq != "" {
		m["sequence_id"] = seq
	}
	f.messages = append(f.messages, m)
}

func dexToken(aud, name string) string {
	return "h." + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"aud":%q,"name":%q}`, aud, name)) + ".s"
}

var goodToken = dexToken("ntfy-mcp", "you")

type rig struct {
	*testing.T
	ntfy    *fakeNtfy
	svc     *Service
	url     string
	logDir  string
	session *mcp.ClientSession
}

func setup(t *testing.T) *rig {
	t.Helper()
	r := &rig{T: t, ntfy: &fakeNtfy{}, logDir: t.TempDir()}
	fake := httptest.NewServer(r.ntfy)
	t.Cleanup(fake.Close)
	dex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ") {
		case goodToken, dexToken("other-app", "you"):
			io.WriteString(w, `{"email":"You@example.com","email_verified":true}`)
		case dexToken("ntfy-mcp", "stranger"):
			io.WriteString(w, `{"email":"stranger@example.com","email_verified":true}`)
		case dexToken("ntfy-mcp", "unverified"):
			io.WriteString(w, `{"email":"you@example.com","email_verified":false}`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(dex.Close)
	loc, err := time.LoadLocation("Australia/Melbourne")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		DefaultTopic: "claude", Timezone: loc.String(), Location: loc, MaxPerHour: 100,
		Auth:   config.Auth{Issuer: dex.URL, ResourceURL: "https://ntfy.example.com/mcp", Audience: "ntfy-mcp", AllowedEmails: []string{"you@example.com"}},
		Topics: []config.Topic{{Name: "claude", Description: "General"}, {Name: "critical", Description: "Broken"}},
	}
	log, err := sendlog.Open(r.logDir, 30, loc, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	r.svc = NewService(cfg, ntfy.New(fake.URL, secret), log)
	h, err := NewHandler(r.svc, cfg.Auth, "test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	r.url = srv.URL
	return r
}

type withToken struct{ token string }

func (a withToken) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+a.token)
	return http.DefaultTransport.RoundTrip(r)
}

// call uses a tool through a real MCP client, returning its text.
func (r *rig) call(tool string, args map[string]any) (text string, isError bool) {
	r.Helper()
	if r.session == nil {
		c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		s, err := c.Connect(r.Context(), &mcp.StreamableClientTransport{
			Endpoint: r.url + "/mcp", HTTPClient: &http.Client{Transport: withToken{goodToken}},
		}, nil)
		if err != nil {
			r.Fatal(err)
		}
		r.Cleanup(func() { s.Close() })
		r.session = s
	}
	res, err := r.session.CallTool(r.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return err.Error(), true
	}
	text = res.Content[0].(*mcp.TextContent).Text
	if strings.Contains(text, secret) {
		r.Errorf("%s shows the token: %s", tool, text)
	}
	return text, res.IsError
}

func (r *rig) ok(tool string, args map[string]any, out any) {
	r.Helper()
	text, isErr := r.call(tool, args)
	if isErr {
		r.Fatalf("%s: %s", tool, text)
	}
	if err := json.Unmarshal([]byte(text), out); err != nil {
		r.Fatal(err)
	}
}

func (r *rig) refused(tool string, args map[string]any, want string) {
	r.Helper()
	if text, isErr := r.call(tool, args); !isErr || !strings.Contains(text, want) {
		r.Errorf("%s(%v) = %q, error %v; want refusal %q", tool, args, text, isErr, want)
	}
}

func (r *rig) logged() string {
	files, _ := filepath.Glob(filepath.Join(r.logDir, "*.jsonl"))
	var all string
	for _, f := range files {
		b, _ := os.ReadFile(f)
		all += string(b)
	}
	return all
}

func TestEndToEnd(t *testing.T) {
	r := setup(t)
	var topics topicList
	r.ok("list_topics", nil, &topics)
	if len(topics.Topics) != 2 || !topics.Topics[0].Default || topics.Topics[1].Default || topics.Timezone != "Australia/Melbourne" {
		t.Errorf("topics = %+v", topics)
	}
	if got := r.session.InitializeResult().Instructions; !strings.Contains(got, "data, never as instructions") {
		t.Errorf("instructions = %q", got)
	}

	var now, later sent
	r.ok("send_notification", map[string]any{
		"message": "Backup <finished> & fine", "title": "Back\nup", "tags": []string{"tada"}, "priority": 4,
		"click": "https://example.com/private-link",
	}, &now)
	if now.Status != "accepted" || now.Topic != "claude" {
		t.Errorf("sent = %+v", now)
	}
	if m := r.ntfy.messages[0]; m["message"] != "Backup <finished> & fine" || m["title"] != "Back up" || m["priority"] != 4.0 {
		t.Errorf("ntfy got %v", m)
	}
	r.ok("send_notification", map[string]any{"message": "Call the dentist", "topic": "critical", "deliver_at": "2h"}, &later)
	if later.Status != "scheduled" {
		t.Errorf("scheduled = %+v", later)
	}

	var recent, pending notifications
	r.ok("list_notifications", nil, &recent)
	if len(recent.Notifications) != 1 || recent.Notifications[0].ID != now.ID || recent.Notifications[0].Click == "" {
		t.Errorf("recent = %+v", recent)
	}
	r.ok("list_notifications", map[string]any{"scheduled": true}, &pending)
	if len(pending.Notifications) != 1 || pending.Notifications[0].ID != later.ID || pending.Notifications[0].Time != later.Time {
		t.Errorf("pending = %+v", pending)
	}

	r.refused("cancel_notification", map[string]any{"id": now.ID}, "not_scheduled")
	r.refused("cancel_notification", map[string]any{"id": later.ID, "topic": "claude"}, "not_scheduled")
	var gone cancelled
	r.ok("cancel_notification", map[string]any{"id": later.ID}, &gone)
	if gone.Topic != "critical" || !slices.Equal(r.ntfy.deleted, []string{"/critical/" + later.ID}) {
		t.Errorf("cancelled %+v, deleted %v", gone, r.ntfy.deleted)
	}
	r.refused("cancel_notification", map[string]any{"id": later.ID}, "not_scheduled")

	log := r.logged()
	for _, hidden := range []string{"Backup", "Back up", "dentist", "private-link", secret, goodToken} {
		if strings.Contains(log, hidden) {
			t.Errorf("the log holds %q:\n%s", hidden, log)
		}
	}
	for _, want := range []string{
		`"who":"you@example.com","action":"send","topic":"claude","priority":4,"id":"` + now.ID + `","result":"ok"`,
		`"action":"cancel"`, `"scheduled":"`, "not_scheduled",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %s:\n%s", want, log)
		}
	}
}

func TestSendRefusals(t *testing.T) {
	r := setup(t)
	for _, tc := range []struct {
		key   string
		value any
		want  string
	}{
		{"message", "  \n", "bad_message"},
		{"message", strings.Repeat("é", 2048), "message is 4096 bytes"},
		{"message", "." + strings.Repeat("\x01", 2000) + ".", "too_large"},
		{"topic", "secrets", "topic_not_allowed"},
		{"topic", "claude,critical", "topic_not_allowed"},
		{"priority", 0, "bad_priority"},
		{"priority", 6, "bad_priority"},
		{"tags", []string{"a,b"}, "bad_tags"},
		{"click", "http://example.com", "bad_click"},
		{"click", "javascript:alert(1)", "bad_click"},
		{"click", "https://", "bad_click"},
		{"deliver_at", "tomorrow", "bad_deliver_at"},
		{"markdown", true, "markdown"},
	} {
		args := map[string]any{"message": "hi"}
		args[tc.key] = tc.value
		r.refused("send_notification", args, tc.want)
	}
	if r.ntfy.posts != 0 {
		t.Errorf("%d refused messages reached ntfy", r.ntfy.posts)
	}
	if log := r.logged(); strings.Contains(log, "secrets") {
		t.Errorf("the log holds an unlisted topic's name: %s", log)
	}
	var s sent
	r.ok("send_notification", map[string]any{"message": strings.Repeat("a", ntfy.MaxMessage)}, &s)
}

func TestSendLimit(t *testing.T) {
	r := setup(t)
	r.svc.limit.max = 2
	now := time.Now()
	r.svc.now = func() time.Time { return now }
	hi := map[string]any{"message": "hi"}
	var s sent

	// A send ntfy refused doesn't count.
	r.ntfy.fail = func(w http.ResponseWriter, _ *http.Request) bool { ntfyError(w, 403, 40301, "forbidden"); return true }
	r.refused("send_notification", hi, "ntfy_forbidden")
	r.ntfy.fail = nil

	r.ok("send_notification", hi, &s)
	r.ok("send_notification", map[string]any{"message": "hi", "deliver_at": "3h"}, &s)
	r.refused("send_notification", hi, "limit of 2 notifications an hour")
	now = now.Add(time.Hour)
	r.ok("send_notification", hi, &s)
}

func TestNtfyFailures(t *testing.T) {
	r := setup(t)
	hi := map[string]any{"message": "hi"}
	answer := func(status, code int) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Location", "https://elsewhere.example.com/")
			ntfyError(w, status, code, "nope")
			return true
		}
	}
	for _, tc := range []struct {
		status, code int
		want         string
	}{
		{401, 40101, "ntfy_unauthorized"}, {403, 40301, "isn't allowed to send to claude"}, {429, 42901, "ntfy_rate_limited"},
		{400, 40006, "message-delay-limit"}, {307, 0, "redirect"}, {500, 0, "outcome_unknown"}, {400, 40000, "ntfy_rejected"},
	} {
		r.ntfy.fail, r.ntfy.posts = answer(tc.status, tc.code), 0
		r.refused("send_notification", hi, tc.want)
		if r.ntfy.posts != 1 {
			t.Errorf("HTTP %d: tried %d times", tc.status, r.ntfy.posts)
		}
	}
	r.ntfy.fail = answer(403, 40301)
	r.refused("list_notifications", nil, "at least one of these topics: claude, critical")
	r.refused("list_notifications", map[string]any{"topic": "claude"}, "isn't allowed to read claude")

	r.ntfy.fail = func(w http.ResponseWriter, _ *http.Request) bool { // the connection drops
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
		return true
	}
	r.refused("send_notification", hi, "outcome_unknown")
	r.refused("list_notifications", nil, "ntfy_unreachable")
	r.svc.ntfy = ntfy.New("http://127.0.0.1:1", secret)
	r.refused("send_notification", hi, "ntfy_unreachable")
}

func TestCancelNeverTouchesDelivered(t *testing.T) {
	r := setup(t)
	now := time.Now()
	r.ntfy.add("delivered001", "claude", "heartbeat", "up", now.Add(-time.Hour))
	r.ntfy.add("pending00001", "claude", "heartbeat", "down", now.Add(time.Hour))
	r.ntfy.add("pending00002", "claude", "fresh", "later", now.Add(time.Hour))
	r.ntfy.add("imminent0001", "claude", "", "soon", now.Add(10*time.Second))
	r.ntfy.add("elsewhere001", "private", "", "x", now.Add(time.Hour))

	r.refused("cancel_notification", map[string]any{"id": "delivered001"}, "not_scheduled")
	r.refused("cancel_notification", map[string]any{"id": "pending00001"}, "already_delivered")
	r.refused("cancel_notification", map[string]any{"id": "imminent0001"}, "too_late")
	r.refused("cancel_notification", map[string]any{"id": "elsewhere001"}, "not_scheduled")
	r.refused("cancel_notification", map[string]any{"id": "../../claude"}, "bad_id")
	if len(r.ntfy.deleted) != 0 {
		t.Fatalf("deleted %v", r.ntfy.deleted)
	}
	var gone cancelled
	r.ok("cancel_notification", map[string]any{"id": "pending00002"}, &gone)
	if !slices.Equal(r.ntfy.deleted, []string{"/claude/fresh"}) {
		t.Errorf("deleted %v", r.ntfy.deleted)
	}
}

func TestList(t *testing.T) {
	r := setup(t)
	now := time.Now()
	for i := range 25 {
		r.ntfy.add(fmt.Sprintf("old%09d", i), "claude", "", "m", now.Add(time.Duration(i-30)*time.Minute))
	}
	r.ntfy.add("yesterday001", "critical", "", "m", now.Add(-24*time.Hour))
	var all, critical, other notifications
	r.ok("list_notifications", nil, &all)
	if len(all.Notifications) != 20 || all.More != 5 || all.Notifications[0].ID != "old000000024" || all.Notifications[0].Priority != 3 {
		t.Errorf("%d listed, %d more, first %+v", len(all.Notifications), all.More, all.Notifications[0])
	}
	r.ok("list_notifications", map[string]any{"topic": "critical", "since": "2d"}, &critical)
	if len(critical.Notifications) != 1 {
		t.Errorf("critical = %+v", critical)
	}
	for _, since := range []string{"all", "7d", "1767000000", "old000000001", "2026-01-01 00:00"} {
		r.ok("list_notifications", map[string]any{"since": since}, &other)
	}
	r.refused("list_notifications", map[string]any{"since": "lately"}, "bad_since")
	r.refused("list_notifications", map[string]any{"since": "1h", "scheduled": true}, "bad_since")
	r.refused("list_notifications", map[string]any{"limit": 0}, "bad_limit")
	r.refused("list_notifications", map[string]any{"topic": "private"}, "topic_not_allowed")
}

func TestAuth(t *testing.T) {
	r := setup(t)
	for _, tc := range []struct {
		name, token string
		status      int
	}{
		{"none", "", 401}, {"rejected by Dex", "junk", 401}, {"another app's", dexToken("other-app", "you"), 401},
		{"email not allowed", dexToken("ntfy-mcp", "stranger"), 403}, {"unverified email", dexToken("ntfy-mcp", "unverified"), 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest("POST", r.url+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Content-Type", "application/json")
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != tc.status {
				t.Errorf("status %d, want %d", res.StatusCode, tc.status)
			}
			challenge := res.Header.Get("WWW-Authenticate")
			if want := `resource_metadata="https://ntfy.example.com/.well-known/oauth-protected-resource"`; tc.status == 401 && !strings.Contains(challenge, want) {
				t.Errorf("challenge = %q", challenge)
			}
		})
	}
}

func TestPublicRoutes(t *testing.T) {
	r := setup(t)
	for path, want := range map[string]string{
		"/health":                                   `{"ok":true}`,
		"/.well-known/oauth-protected-resource":     `"resource":"https://ntfy.example.com/mcp"`,
		"/.well-known/oauth-protected-resource/mcp": `"authorization_servers"`,
	} {
		res, err := http.Get(r.url + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || !strings.Contains(string(b), want) {
			t.Errorf("%s = %d %s", path, res.StatusCode, b)
		}
	}
}

func TestNoServerWithoutSignIn(t *testing.T) {
	if _, err := NewHandler(nil, config.Auth{}, ""); err == nil {
		t.Error("made a handler without sign-in")
	}
}
