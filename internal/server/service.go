package server

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/RolandWarburton/ntfy-mcp/internal/config"
	"github.com/RolandWarburton/ntfy-mcp/internal/ntfy"
	"github.com/RolandWarburton/ntfy-mcp/internal/sendlog"
	"github.com/RolandWarburton/ntfy-mcp/internal/when"
)

// Error is a refusal worded for Claude. Code is also what the log records.
type Error struct{ Code, Msg string }

func (e *Error) Error() string { return e.Code + ": " + e.Msg }

func refuse(code, format string, args ...any) *Error {
	return &Error{code, fmt.Sprintf(format, args...)}
}

// Service does what the tools ask.
type Service struct {
	cfg   *config.Config
	ntfy  *ntfy.Client
	log   *sendlog.Log
	limit *limiter
	now   func() time.Time
}

func NewService(cfg *config.Config, client *ntfy.Client, log *sendlog.Log) *Service {
	return &Service{cfg: cfg, ntfy: client, log: log, limit: &limiter{max: cfg.MaxPerHour}, now: time.Now}
}

type topicInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Default     bool   `json:"default,omitempty"`
}

type topicList struct {
	Topics   []topicInfo `json:"topics"`
	Now      string      `json:"now"`
	Timezone string      `json:"timezone"`
}

func (s *Service) Topics() topicList {
	out := topicList{Now: s.stamp(s.now()), Timezone: s.cfg.Timezone}
	for _, t := range s.cfg.Topics {
		out.Topics = append(out.Topics, topicInfo{t.Name, t.Description, t.Name == s.cfg.DefaultTopic})
	}
	return out
}

type sent struct {
	ID     string `json:"id"`
	Topic  string `json:"topic"`
	Status string `json:"status"` // accepted or scheduled
	Time   string `json:"time"`   // when sent, or due
}

func (s *Service) Send(ctx context.Context, in sendArgs) (out *sent, err error) {
	entry := sendlog.Entry{Who: caller(ctx), Action: "send"}
	defer func() { s.record(entry, err) }()

	topics, err := s.topics(in.Topic, s.cfg.DefaultTopic)
	if err != nil {
		return nil, err
	}
	entry.Topic = topics[0]
	m, err := message(in)
	if err != nil {
		return nil, err
	}
	m.Topic, entry.Priority = topics[0], m.Priority

	now := s.now()
	var at time.Time
	if in.DeliverAt != "" {
		if at, err = when.Delivery(in.DeliverAt, now, s.cfg.Location); err != nil {
			return nil, refuse("bad_deliver_at", "deliver_at %v", err)
		}
		entry.Scheduled = s.stamp(at)
	}
	if retry, ok := s.limit.take(now); !ok {
		return nil, refuse("send_limit", "the limit of %d notifications an hour is reached. The next can be sent at %s",
			s.limit.max, s.stamp(retry))
	}
	got, err := s.ntfy.Publish(ctx, m, at)
	if err != nil {
		if e, ok := errors.AsType[*ntfy.Error](err); ok && e.Kind != ntfy.KindUncertain {
			s.limit.give(now) // it definitely didn't go
		}
		return nil, err
	}
	entry.ID = got.ID
	out = &sent{ID: got.ID, Topic: m.Topic, Status: "accepted", Time: s.stamp(time.Unix(got.Time, 0))}
	if !at.IsZero() {
		out.Status = "scheduled"
	}
	return out, nil
}

// message checks everything about a notification but its topic and time.
func message(in sendArgs) (m ntfy.Outgoing, err error) {
	text := strings.TrimSpace(in.Message) // ntfy trims it too
	if text == "" {
		return m, refuse("bad_message", "message must not be empty")
	}
	if n := len(text); n > ntfy.MaxMessage {
		return m, refuse("message_too_long", "message is %d bytes and ntfy allows %d. Shorten it, or link to the rest with click", n, ntfy.MaxMessage)
	}
	priority := 3
	if in.Priority != nil {
		priority = *in.Priority
	}
	if priority < 1 || priority > 5 {
		return m, refuse("bad_priority", "priority must be 1 to 5")
	}
	for _, t := range in.Tags {
		if strings.TrimSpace(t) == "" || strings.ContainsFunc(t, func(r rune) bool { return r == ',' || unicode.IsControl(r) }) {
			return m, refuse("bad_tags", "each tag must be non-empty text without commas")
		}
	}
	if in.Click != "" {
		u, err := url.Parse(in.Click)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return m, refuse("bad_click", "click must be a full https:// URL")
		}
	}
	return ntfy.Outgoing{
		Message: text, Title: strings.Join(strings.Fields(in.Title), " "), // a title is one line
		Priority: priority, Tags: in.Tags, Click: in.Click,
	}, nil
}

type notification struct {
	ID       string   `json:"id"`
	Topic    string   `json:"topic"`
	Time     string   `json:"time"`
	Title    string   `json:"title,omitempty"`
	Message  string   `json:"message"`
	Priority int      `json:"priority"`
	Tags     []string `json:"tags,omitempty"`
	Click    string   `json:"click,omitempty"`
}

type notifications struct {
	Scheduled     bool           `json:"scheduled"` // true: not delivered yet
	Notifications []notification `json:"notifications"`
	More          int            `json:"more,omitempty"` // matches left out by limit
}

func (s *Service) List(ctx context.Context, in listArgs) (*notifications, error) {
	topics, err := s.topics(in.Topic, "")
	if err != nil {
		return nil, err
	}
	limit := 20
	if in.Limit != nil {
		limit = *in.Limit
	}
	if limit < 1 || limit > 100 {
		return nil, refuse("bad_limit", "limit must be 1 to 100")
	}

	var found []ntfy.Message
	if in.Scheduled {
		if in.Since != "" {
			return nil, refuse("bad_since", "since doesn't apply to scheduled messages: every one still waiting is listed")
		}
		if found, err = s.pending(ctx, topics); err != nil {
			return nil, err
		}
	} else {
		since, err := s.since(in.Since)
		if err != nil {
			return nil, err
		}
		if found, err = s.ntfy.Poll(ctx, topics, since, false); err != nil {
			return nil, err
		}
		slices.Reverse(found) // ntfy gives the oldest first
	}

	out := &notifications{Scheduled: in.Scheduled, Notifications: []notification{}}
	for i, m := range found {
		if i == limit {
			out.More = len(found) - limit
			break
		}
		if m.Priority == 0 {
			m.Priority = 3 // ntfy leaves the default out
		}
		out.Notifications = append(out.Notifications, notification{
			ID: m.ID, Topic: m.Topic, Time: s.stamp(time.Unix(m.Time, 0)), Title: m.Title,
			Message: m.Message, Priority: m.Priority, Tags: m.Tags, Click: m.Click,
		})
	}
	return out, nil
}

// pending lists messages still to be delivered, soonest first. ntfy doesn't
// mark them, but only they have a time in the future.
func (s *Service) pending(ctx context.Context, topics []string) ([]ntfy.Message, error) {
	now := s.now().Unix()
	found, err := s.ntfy.Poll(ctx, topics, strconv.FormatInt(now, 10), true)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(found, func(m ntfy.Message) bool { return m.Time <= now }), nil
}

var messageID = regexp.MustCompile(`^[A-Za-z0-9]{12}$`)

// since turns Claude's value into one ntfy takes.
func (s *Service) since(v string) (string, error) {
	if v = strings.TrimSpace(v); v == "" {
		v = "12h"
	}
	if v == "all" {
		return v, nil
	}
	if d, ok := when.Duration(v); ok {
		return strconv.FormatInt(s.now().Add(-d).Unix(), 10), nil
	}
	if _, err := strconv.ParseUint(v, 10, 40); err == nil || messageID.MatchString(v) {
		return v, nil
	}
	t, err := when.DateTime(v, s.cfg.Location)
	if err != nil {
		return "", refuse("bad_since", "since must be a duration such as 12h or 7d, a date and time, a Unix time, a message ID or all")
	}
	return strconv.FormatInt(t.Unix(), 10), nil
}

type cancelled struct {
	ID     string `json:"id"`
	Topic  string `json:"topic"`
	Status string `json:"status"`
	Time   string `json:"was_due"`
}

// cancelMargin is how close to delivery a cancel is refused. It's longer than
// the request can take, so a message is never delivered between the check and
// the delete, which would make the delete remove it from phones.
const cancelMargin = ntfy.Timeout + 5*time.Second

func (s *Service) Cancel(ctx context.Context, in cancelArgs) (out *cancelled, err error) {
	entry := sendlog.Entry{Who: caller(ctx), Action: "cancel"}
	defer func() { s.record(entry, err) }()

	topics, err := s.topics(in.Topic, "")
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(in.ID)
	if !messageID.MatchString(id) {
		return nil, refuse("bad_id", "id must be a message ID from send_notification or list_notifications")
	}
	entry.ID = id
	found, err := s.pending(ctx, topics)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(found, func(m ntfy.Message) bool { return m.ID == id })
	if i < 0 || !slices.Contains(topics, found[i].Topic) {
		return nil, refuse("not_scheduled", "no scheduled message with that ID is waiting. It may have been delivered or cancelled already")
	}
	m := found[i]
	due := time.Unix(m.Time, 0)
	entry.Topic, entry.Priority, entry.Scheduled = m.Topic, m.Priority, s.stamp(due)

	sequence := m.ID
	if m.SequenceID != "" && m.SequenceID != m.ID {
		// Another program's updatable notification. Deleting it would also
		// take any delivered version off the phone.
		sequence = m.SequenceID
		delivered, err := s.ntfy.Poll(ctx, []string{m.Topic}, "all", false)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(delivered, func(d ntfy.Message) bool { return d.SequenceID == sequence || d.ID == sequence }) {
			return nil, refuse("already_delivered", "an earlier version of that message has been delivered, and cancelling would remove that too")
		}
	}
	if due.Before(s.now().Add(cancelMargin)) {
		return nil, refuse("too_late", "that message is about to be delivered, so it can't be cancelled safely")
	}
	if err := s.ntfy.Delete(ctx, m.Topic, sequence); err != nil {
		return nil, err
	}
	return &cancelled{ID: m.ID, Topic: m.Topic, Status: "cancelled", Time: s.stamp(due)}, nil
}

// topics checks name against the config. Without a name it's fallback, or
// every topic if that's empty too.
func (s *Service) topics(name, fallback string) ([]string, error) {
	var all []string
	for _, t := range s.cfg.Topics {
		all = append(all, t.Name)
	}
	if name == "" {
		name = fallback
	}
	if name == "" {
		return all, nil
	}
	if !slices.Contains(all, name) {
		return nil, refuse("topic_not_allowed", "that topic isn't one of: %s", strings.Join(all, ", "))
	}
	return []string{name}, nil
}

func (s *Service) stamp(t time.Time) string { return t.In(s.cfg.Location).Format(time.RFC3339) }

// record logs an outcome by its code: the error's text could quote the message.
func (s *Service) record(e sendlog.Entry, err error) {
	e.Result = "ok"
	if err != nil {
		e.Result = "error"
		if r, ok := errors.AsType[*Error](err); ok {
			e.Result = r.Code
		} else if r, ok := errors.AsType[*ntfy.Error](err); ok {
			e.Result = r.Kind
		}
	}
	s.log.Write(e)
}
