package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const good = `
default_topic = "claude"
[ntfy]
url = "https://ntfy.example.com/"
[auth]
issuer = "https://auth.example.com"
resource_url = "https://ntfy.example.com/mcp"
allowed_emails = ["you@example.com"]
[[topics]]
name = "claude"
description = "General"
[[topics]]
name = "critical"
description = "Broken"
`

func load(t *testing.T, text string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

func TestLoadDefaults(t *testing.T) {
	c, err := load(t, good)
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxPerHour != 100 || c.Log.RetentionDays != 30 || c.Auth.Audience != "ntfy-mcp" ||
		c.Location.String() != "Australia/Melbourne" || c.Ntfy.URL != "https://ntfy.example.com" ||
		len(c.Topics) != 2 || c.Topics[0].Name != "claude" {
		t.Errorf("got %+v", c)
	}
}

func TestExampleFile(t *testing.T) {
	if _, err := Load("../../config.example.toml"); err != nil {
		t.Fatal(err)
	}
}

func TestLoadRefuses(t *testing.T) {
	for _, tc := range []struct{ name, old, new, want string }{
		{"unknown key", "[ntfy]", "topic = 1\n[ntfy]", `unknown setting "topic"`},
		{"unknown nested key", "[auth]", "[auth]\nemails = []", `unknown setting "auth.emails"`},
		{"duplicate topic", `"critical"`, `"claude"`, `"claude" is listed twice`},
		{"bad topic", `"critical"`, `"a/b"`, "must be 1-64"},
		{"no description", `"Broken"`, `""`, "needs a description"},
		{"default not listed", `default_topic = "claude"`, `default_topic = "other"`, `"other" isn't in`},
		{"no default", `default_topic = "claude"`, "", "default_topic must be set"},
		{"timezone", "[ntfy]", "timezone = \"Mars/Base\"\n[ntfy]", "timezone"},
		{"local timezone", "[ntfy]", "timezone = \"Local\"\n[ntfy]", "timezone"},
		{"cap", "[ntfy]", "max_per_hour = 0\n[ntfy]", "max_per_hour"},
		{"retention", "[auth]", "[log]\nretention_days = 0\n[auth]", "retention_days"},
		{"no issuer", `issuer = "https://auth.example.com"`, "", "auth.issuer must be set"},
		{"no resource", `resource_url = "https://ntfy.example.com/mcp"`, "", "auth.resource_url must be set"},
		{"no emails", `"you@example.com"`, "", "auth.allowed_emails"},
		{"bad email", `"you@example.com"`, `"you"`, "isn't an email"},
		{"plain http", `url = "https://ntfy.example.com/"`, `url = "http://ntfy.example.com"`, "must start with https"},
		{"topic in URL", `ntfy.example.com/"`, `ntfy.example.com/claude"`, "server's root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(good, tc.old) {
				t.Fatal("nothing to replace")
			}
			_, err := load(t, strings.Replace(good, tc.old, tc.new, 1))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := load(t, strings.Replace(good, "https://ntfy.example.com/\"", "http://ntfy\"", 1)); err != nil {
		t.Errorf("a container name over http: %v", err)
	}
}

func TestToken(t *testing.T) {
	for value, ok := range map[string]bool{"tk_abc123": true, "": false, "hunter2secret": false, "tk_a b": false} {
		t.Setenv("NTFY_TOKEN", value)
		_, err := Token()
		if (err == nil) != ok {
			t.Errorf("%q: %v", value, err)
		}
		if err != nil && value != "" && strings.Contains(err.Error(), value) {
			t.Errorf("error shows the value: %v", err)
		}
	}
}
