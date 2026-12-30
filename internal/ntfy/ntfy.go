// Package ntfy is a small client for an ntfy server: publish, read cached
// messages, and cancel a scheduled one. Checked against ntfy 2.27.0.
package ntfy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// Timeout bounds every request.
	Timeout = 10 * time.Second
	// MaxMessage is the longest message ntfy keeps as text. Its limit is 4096
	// bytes, but one of exactly that length already counts as too long.
	MaxMessage = 4095
	// maxBody is ntfy's limit on the whole JSON request.
	maxBody = 8192
	// maxResponse is the most that's read of any reply.
	maxResponse = 16 << 20
)

// Kinds of Error.
const (
	KindUnauthorized = "ntfy_unauthorized"
	KindForbidden    = "ntfy_forbidden"
	KindRateLimited  = "ntfy_rate_limited"
	KindDelay        = "ntfy_delay_too_long"
	KindTooLarge     = "too_large"
	KindRejected     = "ntfy_rejected"
	KindUnreachable  = "ntfy_unreachable"
	KindUncertain    = "outcome_unknown" // the request may have been carried out
)

// Error is a failure worded for Claude. It never holds the token.
type Error struct{ Kind, Msg string }

func (e *Error) Error() string { return e.Msg }

func fail(kind, format string, args ...any) *Error { return &Error{kind, fmt.Sprintf(format, args...)} }

// Outgoing is a message to publish.
type Outgoing struct {
	Topic    string   `json:"topic"`
	Message  string   `json:"message"`
	Title    string   `json:"title,omitempty"`
	Priority int      `json:"priority,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	Click    string   `json:"click,omitempty"`
	Delay    string   `json:"delay,omitempty"` // Unix time, as text
}

// Message is one that ntfy holds.
type Message struct {
	ID         string   `json:"id"`
	SequenceID string   `json:"sequence_id"` // empty when it's the same as ID
	Time       int64    `json:"time"`        // for a scheduled message, when it will be delivered
	Event      string   `json:"event"`
	Topic      string   `json:"topic"`
	Title      string   `json:"title"`
	Message    string   `json:"message"`
	Priority   int      `json:"priority"`
	Tags       []string `json:"tags"`
	Click      string   `json:"click"`
}

type Client struct {
	base, token string
	http        *http.Client
}

// New makes a client for the server whose root is base.
func New(base, token string) *Client {
	return &Client{base: base, token: token, http: &http.Client{
		Timeout: Timeout,
		// Never carry the token to wherever a redirect points.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Publish sends m, or schedules it if at isn't zero. It never retries: that
// could deliver a message twice.
func (c *Client) Publish(ctx context.Context, m Outgoing, at time.Time) (*Message, error) {
	if !at.IsZero() {
		m.Delay = strconv.FormatInt(at.Unix(), 10)
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false) // <, > and & would each take six bytes of ntfy's limit
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	if body.Len() >= maxBody {
		return nil, fail(KindTooLarge, "the notification is too large for ntfy with its title, tags and link included. Shorten it")
	}
	res, err := c.do(ctx, http.MethodPost, "/", &body, []string{m.Topic}, "send to")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var sent Message
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&sent); err != nil || sent.ID == "" {
		return nil, uncertain()
	}
	return &sent, nil
}

// Poll reads the messages ntfy holds for topics, oldest first. since is
// ntfy's: a Unix time, a message ID, a Go duration or "all". scheduled adds those not
// delivered yet.
func (c *Client) Poll(ctx context.Context, topics []string, since string, scheduled bool) ([]Message, error) {
	q := url.Values{"poll": {"1"}, "since": {since}}
	if scheduled {
		q.Set("sched", "1")
	}
	res, err := c.do(ctx, http.MethodGet, "/"+strings.Join(topics, ",")+"/json?"+q.Encode(), nil, topics, "read")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	var out []Message
	body := &io.LimitedReader{R: res.Body, N: maxResponse}
	lines := bufio.NewScanner(body)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}
		var m Message
		if err := json.Unmarshal(lines.Bytes(), &m); err != nil {
			if body.N <= 0 {
				break // cut off mid-line by the limit
			}
			return nil, fail(KindRejected, "ntfy's reply isn't the message list expected. Check ntfy.url in the server's config")
		}
		if m.Event == "message" {
			out = append(out, m)
		}
	}
	if body.N <= 0 {
		return nil, fail(KindTooLarge, "there are too many messages to read at once. Ask for one topic or a shorter time")
	}
	if lines.Err() != nil {
		return nil, fail(KindUnreachable, "the connection to ntfy failed while reading messages")
	}
	return out, nil
}

// Delete removes the scheduled message with this sequence ID. ntfy also tells
// phones to remove any delivered message that has it, so check for one first.
func (c *Client) Delete(ctx context.Context, topic, sequenceID string) error {
	res, err := c.do(ctx, http.MethodDelete, "/"+topic+"/"+url.PathEscape(sequenceID), nil, []string{topic}, "cancel messages on")
	if err != nil {
		return err
	}
	res.Body.Close()
	return nil
}

func uncertain() *Error {
	return fail(KindUncertain, "ntfy didn't confirm the request, so it may or may not have worked. Check list_notifications before trying again")
}

// do makes a request and turns anything but 200 into an *Error. verb and
// topics word the refusals.
func (c *Client) do(ctx context.Context, method, path string, body io.Reader, topics []string, verb string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, fail(KindRejected, "couldn't make the request to ntfy")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		op, ok := errors.AsType[*net.OpError](err)
		if method == http.MethodGet || ok && op.Op == "dial" {
			return nil, fail(KindUnreachable, "can't reach the ntfy server")
		}
		return nil, uncertain()
	}
	if res.StatusCode == http.StatusOK {
		return res, nil
	}
	defer res.Body.Close()
	var e struct {
		Code  int    `json:"code"`
		Error string `json:"error"`
	}
	json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&e)

	list := strings.Join(topics, ", ")
	switch {
	case e.Code == 40006:
		return nil, fail(KindDelay, "ntfy refused the delivery time as too far ahead. Its message-delay-limit setting (3 days by default) must be raised to allow it")
	case res.StatusCode == http.StatusUnauthorized:
		return nil, fail(KindUnauthorized, "ntfy didn't accept the server's token. NTFY_TOKEN needs replacing")
	case res.StatusCode == http.StatusForbidden && len(topics) > 1:
		return nil, fail(KindForbidden, "ntfy refused, because its token can't %s at least one of these topics: %s. "+
			"Check the ntfy user's access to each one, or ask for a single topic", verb, list)
	case res.StatusCode == http.StatusForbidden:
		return nil, fail(KindForbidden, "ntfy's token isn't allowed to %s %s. Check the ntfy user's access to that topic", verb, list)
	case res.StatusCode == http.StatusTooManyRequests:
		return nil, fail(KindRateLimited, "ntfy's own rate limit was reached. Try again later")
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return nil, fail(KindRejected, "ntfy answered with a redirect, which isn't followed. Check ntfy.url in the server's config")
	case res.StatusCode >= 500 && method != http.MethodGet:
		return nil, uncertain()
	}
	reason := e.Error
	if len(reason) > 200 || reason == "" {
		reason = "no reason given"
	}
	return nil, fail(KindRejected, "ntfy refused the request (HTTP %d: %s)", res.StatusCode, reason)
}
