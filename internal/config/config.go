// Package config reads config.toml and checks it, so that a mistake stops the
// server at startup rather than surfacing in a tool call.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Config is config.toml. The ntfy token isn't in it: see Token.
type Config struct {
	DefaultTopic string  `toml:"default_topic"`
	Timezone     string  `toml:"timezone"`     // IANA name; default Australia/Melbourne
	MaxPerHour   int     `toml:"max_per_hour"` // sends allowed in any hour; default 100
	Ntfy         Ntfy    `toml:"ntfy"`
	Auth         Auth    `toml:"auth"`
	Log          Log     `toml:"log"`
	Topics       []Topic `toml:"topics"`

	Location *time.Location `toml:"-"` // Timezone, loaded
}

type Ntfy struct {
	URL string `toml:"url"` // the ntfy server's root
}

// Auth is the Dex sign-in. There is no way to run without it.
type Auth struct {
	Issuer        string   `toml:"issuer"`       // Dex's URL
	ResourceURL   string   `toml:"resource_url"` // public URL of /mcp
	Audience      string   `toml:"audience"`     // the Dex client; default ntfy-mcp
	AllowedEmails []string `toml:"allowed_emails"`
}

type Log struct {
	Dir           string `toml:"dir"`            // default /data/log
	RetentionDays int    `toml:"retention_days"` // default 30
}

type Topic struct {
	Name        string `toml:"name"`
	Description string `toml:"description"` // tells Claude when to use it
}

// ValidTopic is ntfy's own rule for topic names.
var ValidTopic = regexp.MustCompile(`^[-_A-Za-z0-9]{1,64}$`)

// Load reads and checks the file at path.
func Load(path string) (*Config, error) {
	c := Config{
		Timezone:   "Australia/Melbourne",
		MaxPerHour: 100,
		Auth:       Auth{Audience: "ntfy-mcp"},
		Log:        Log{Dir: "/data/log", RetentionDays: 30},
	}
	md, err := toml.DecodeFile(path, &c)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var problems []error
	for _, k := range md.Undecoded() {
		problems = append(problems, fmt.Errorf("unknown setting %q", k.String()))
	}
	problems = append(problems, c.check()...)
	if len(problems) > 0 {
		return nil, fmt.Errorf("%s:\n%w", path, errors.Join(problems...))
	}
	return &c, nil
}

func (c *Config) check() (problems []error) {
	bad := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }

	seen := map[string]bool{}
	for i, t := range c.Topics {
		switch {
		case !ValidTopic.MatchString(t.Name):
			bad("topics: name %q (number %d) must be 1-64 letters, digits, - or _", t.Name, i+1)
		case seen[t.Name]:
			bad("topics: %q is listed twice", t.Name)
		case strings.TrimSpace(t.Description) == "":
			bad("topics: %q needs a description, so Claude knows when to use it", t.Name)
		}
		seen[t.Name] = true
	}
	switch {
	case len(c.Topics) == 0:
		bad("topics: list at least one [[topics]] block")
	case c.DefaultTopic == "":
		bad("default_topic must be set")
	case !seen[c.DefaultTopic]:
		bad("default_topic %q isn't in the [[topics]] blocks", c.DefaultTopic)
	}

	// LoadLocation also takes "" and "Local", which would depend on the host.
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil || c.Timezone == "" || c.Timezone == "Local" {
		bad("timezone %q isn't a timezone name such as Australia/Melbourne", c.Timezone)
	}
	c.Location = loc

	if c.MaxPerHour < 1 {
		bad("max_per_hour must be at least 1")
	}
	if c.Log.Dir == "" {
		bad("log.dir must be set")
	}
	if c.Log.RetentionDays < 1 {
		bad("log.retention_days must be at least 1")
	}

	if u := checkURL(&problems, "ntfy.url", c.Ntfy.URL); u != nil {
		if strings.Trim(u.Path, "/") != "" {
			bad("ntfy.url must be the server's root, without a path or topic")
		}
		c.Ntfy.URL = strings.TrimRight(c.Ntfy.URL, "/")
	}
	checkURL(&problems, "auth.issuer", c.Auth.Issuer)
	checkURL(&problems, "auth.resource_url", c.Auth.ResourceURL)
	if c.Auth.Audience == "" {
		bad("auth.audience must be set (the Dex client's ID)")
	}
	if len(c.Auth.AllowedEmails) == 0 {
		bad("auth.allowed_emails must list who may use the server")
	}
	for _, e := range c.Auth.AllowedEmails {
		if !strings.Contains(e, "@") || strings.ContainsAny(e, ", ") {
			bad("auth.allowed_emails: %q isn't an email address", e)
		}
	}
	return problems
}

func checkURL(problems *[]error, name, raw string) *url.URL {
	bad := func(format string, args ...any) *url.URL {
		*problems = append(*problems, fmt.Errorf(name+" "+format, args...))
		return nil
	}
	if raw == "" {
		return bad("must be set")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return bad("isn't a plain URL such as https://example.com")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && private(u.Hostname())) {
		return bad("must start with https:// (http:// is only for localhost or a container name)")
	}
	return u
}

// private reports whether host is this machine or a bare name on a container
// network, where a token can go over plain HTTP.
func private(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback() || ip == nil && !strings.Contains(host, ".")
}

var validToken = regexp.MustCompile(`^tk_[-_A-Za-z0-9]+$`)

// Token reads the ntfy access token from NTFY_TOKEN. Its errors never contain the value.
func Token() (string, error) {
	t := strings.TrimSpace(os.Getenv("NTFY_TOKEN"))
	if t == "" {
		return "", errors.New("NTFY_TOKEN must be set (an ntfy access token)")
	}
	if !validToken.MatchString(t) {
		return "", errors.New("NTFY_TOKEN isn't an ntfy access token: those start with tk_")
	}
	return t, nil
}
