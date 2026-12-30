package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RolandWarburton/ntfy-mcp/internal/config"
	"github.com/RolandWarburton/ntfy-mcp/internal/dexauth"
)

type identityKey struct{}

// caller is the email the request was signed in with.
func caller(ctx context.Context) string {
	who, _ := ctx.Value(identityKey{}).(string)
	return who
}

// dexAuth: claude.ai signs in through Dex and sends the access token; Dex's
// userinfo endpoint vouches for it, the token must have been issued to this
// server's Dex client, and the email must be allowed. Copied from ptouch-print.
type dexAuth struct {
	resourceURL, issuer, audience string
	allowed                       []string
	client                        *http.Client

	mu    sync.Mutex
	cache map[string]cached // sha256(token) -> caller
}

type cached struct {
	email string
	until time.Time
}

// userinfo answers are reused briefly so a burst of tool calls costs one Dex round trip.
const authCacheTTL = time.Minute

// newDexAuth repeats config's checks on what sign-in depends on, so that no
// caller can end up with an open server.
func newDexAuth(c config.Auth) (*dexAuth, error) {
	emails := dexauth.ParseEmails(strings.Join(c.AllowedEmails, ","))
	if c.ResourceURL == "" || c.Issuer == "" || c.Audience == "" || len(emails) == 0 {
		return nil, errors.New("sign-in isn't set up: issuer, resource_url, audience and allowed_emails are all needed")
	}
	return &dexAuth{
		resourceURL: c.ResourceURL, issuer: strings.TrimRight(c.Issuer, "/"), audience: c.Audience, allowed: emails,
		client: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		cache: map[string]cached{},
	}, nil
}

var bearer = regexp.MustCompile(`(?i)^Bearer\s+(\S+)$`)

// require lets a request through only with a token check accepts, putting the
// caller's email in its context.
func (a *dexAuth) require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, reason := http.StatusUnauthorized, "missing bearer token"
		if m := bearer.FindStringSubmatch(r.Header.Get("Authorization")); m != nil {
			var who string
			if who, status, reason = a.check(r.Context(), m[1]); status == 0 {
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identityKey{}, who)))
				return
			}
		}
		if status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", a.challenge(reason))
		}
		writeJSON(w, status, map[string]string{"error": reason})
	})
}

// check returns whose token this is, or an HTTP status and reason.
func (a *dexAuth) check(ctx context.Context, token string) (string, int, string) {
	sum := sha256.Sum256([]byte(token))
	key := hex.EncodeToString(sum[:])
	a.mu.Lock()
	hit, ok := a.cache[key]
	a.mu.Unlock()
	if ok && time.Now().Before(hit.until) {
		return hit.email, 0, ""
	}

	email, err := dexauth.Userinfo(ctx, a.client, a.issuer+"/userinfo", token)
	switch {
	case errors.Is(err, dexauth.ErrNoEmail):
		return "", http.StatusForbidden, "this account has no verified email"
	case errors.Is(err, dexauth.ErrRejected):
		return "", http.StatusUnauthorized, err.Error()
	case err != nil:
		return "", http.StatusServiceUnavailable, "can't reach Dex to check the token"
	}
	// Only tokens issued to this server's Dex client, so one meant for another app can't be replayed here.
	if !slices.Contains(dexauth.Audiences(token), a.audience) {
		return "", http.StatusUnauthorized, "token was not issued to " + a.audience
	}
	if !slices.Contains(a.allowed, email) {
		return "", http.StatusForbidden, email + " is not allowed"
	}

	now := time.Now()
	a.mu.Lock()
	a.cache[key] = cached{email, now.Add(authCacheTTL)}
	for k, v := range a.cache {
		if now.After(v.until) {
			delete(a.cache, k)
		}
	}
	a.mu.Unlock()
	return email, 0, ""
}

func (a *dexAuth) metadata() any {
	return map[string]any{
		"resource":                 a.resourceURL,
		"authorization_servers":    []string{a.issuer},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{"openid", "email", "profile", "offline_access"},
	}
}

func (a *dexAuth) challenge(reason string) string {
	u, _ := url.Parse(a.resourceURL)
	meta := u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource"
	return fmt.Sprintf(`Bearer resource_metadata="%s", error="invalid_token", error_description="%s"`,
		meta, strings.ReplaceAll(reason, `"`, "'"))
}
