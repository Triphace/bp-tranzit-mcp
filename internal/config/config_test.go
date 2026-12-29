package config_test

import (
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/Triphace/bp-tranzit-mcp/internal/config"
)

func load(env map[string]string) (*config.Config, error) {
	return config.Load(func(k string) string { return env[k] })
}

func TestDefaults(t *testing.T) {
	c, err := load(map[string]string{"BKK_API_KEY": " k\n"})
	if err != nil {
		t.Fatal(err)
	}
	want := config.Config{APIKey: "k", Port: 8080, Path: "/mcp", DailyLimit: 500, RequestsPerMinute: 120, CallsPerMinute: 20, CallsPerDay: 200, SharedPerMinute: 60, SharedPerDay: 3000, GrokPerMinute: 30, GrokPerDay: 1000, MusePerMinute: 30, MusePerDay: 1000, GeminiPerMinute: 30, GeminiPerDay: 1000,
		Claude:  []netip.Prefix{netip.MustParsePrefix("160.79.104.0/21"), netip.MustParsePrefix("153.61.208.0/20")},
		Origins: []string{"https://claude.ai", "https://chatgpt.com"}}
	if !reflect.DeepEqual(*c, want) {
		t.Errorf("got %+v, want %+v", *c, want)
	}
}

func TestAllSettings(t *testing.T) {
	c, err := load(map[string]string{
		"BKK_API_KEY": "k", "PORT": "9000", "MCP_PATH": "/b/abc-123", "PAUSED": "true",
		"DAILY_REQUEST_LIMIT": "5", "CLIENT_REQUESTS_PER_MINUTE": "6", "CLIENT_CALLS_PER_MINUTE": "7", "CLIENT_CALLS_PER_DAY": "8",
		"BLOCKED_NETWORKS": "203.0.113.7, 2001:db8:1::/32", "ALLOWED_ORIGINS": "https://Example.com http://localhost:6274",
		"BEHIND_PROXY": "1", "FIRESTORE_COLLECTION": " transit-quota ", "MEASURE_UNTIL": "2027-01-10",
		"SHARED_CALLS_PER_MINUTE": "9", "SHARED_CALLS_PER_DAY": "10", "CHATGPT_NETWORKS": "192.0.2.0/28,192.0.2.64/28", "CLAUDE_NETWORKS": "198.51.100.0/24",
		"GROK_CALLS_PER_MINUTE": "11", "GROK_CALLS_PER_DAY": "12", "MUSE_CALLS_PER_MINUTE": "13", "MUSE_CALLS_PER_DAY": "14",
		"GEMINI_CALLS_PER_MINUTE": "15", "GEMINI_CALLS_PER_DAY": "16",
		"CHATGPT_PATH": "/chatgpt", "CHATGPT_CARD_DOMAIN": "https://example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := config.Config{APIKey: "k", Port: 9000, Path: "/b/abc-123", Paused: true, DailyLimit: 5, Collection: "transit-quota", RequestsPerMinute: 6, CallsPerMinute: 7, CallsPerDay: 8, SharedPerMinute: 9, SharedPerDay: 10, GrokPerMinute: 11, GrokPerDay: 12, MusePerMinute: 13, MusePerDay: 14, GeminiPerMinute: 15, GeminiPerDay: 16, ChatGPTPath: "/chatgpt", ChatGPTCardDomain: "https://example.com", BehindProxy: true, MeasureUntil: "2027-01-10",
		Blocked: []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32"), netip.MustParsePrefix("2001:db8::/32")},
		ChatGPT: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/28"), netip.MustParsePrefix("192.0.2.64/28")},
		Claude:  []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")},
		Origins: []string{"https://example.com", "http://localhost:6274"},
	}
	if !reflect.DeepEqual(*c, want) {
		t.Errorf("got %+v, want %+v", *c, want)
	}
}

func TestMistakesAreAllReported(t *testing.T) {
	_, err := load(map[string]string{
		"PORT": "x", "MCP_PATH": "/health", "PAUSED": "maybe", "DAILY_REQUEST_LIMIT": "0", "BLOCKED_NETWORKS": "10.0.0.0/8,spam", "ALLOWED_ORIGINS": "https://a.example/path",
		"FIRESTORE_COLLECTION": "quota/2026", "MEASURE_UNTIL": "2027-02-30", "CHATGPT_NETWORKS": "openai", "CLAUDE_NETWORKS": "1.2.3", "SHARED_CALLS_PER_DAY": "-1", "CHATGPT_PATH": "/health",
	})
	if err == nil {
		t.Fatal("no error")
	}
	for _, name := range []string{"BKK_API_KEY", "PORT", "MCP_PATH", "PAUSED", "DAILY_REQUEST_LIMIT", "BLOCKED_NETWORKS", "ALLOWED_ORIGINS", "FIRESTORE_COLLECTION", "MEASURE_UNTIL", "CHATGPT_NETWORKS", "CLAUDE_NETWORKS", "SHARED_CALLS_PER_DAY", "CHATGPT_PATH", "CHATGPT_CARD_DOMAIN"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("%s isn't in the error: %v", name, err)
		}
	}
	for _, p := range []string{"mcp", "/", "/mcp/", "/a b", "/{x}"} {
		if _, err := load(map[string]string{"BKK_API_KEY": "k", "MCP_PATH": p}); err == nil {
			t.Errorf("the path %q was accepted", p)
		}
	}
}

func TestThePathForChatGPT(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"without a domain":  {"CHATGPT_PATH": "/chatgpt"},
		"without a path":    {"CHATGPT_CARD_DOMAIN": "https://example.com"},
		"the same path":     {"CHATGPT_PATH": "/mcp", "CHATGPT_CARD_DOMAIN": "https://example.com"},
		"a domain's path":   {"CHATGPT_PATH": "/chatgpt", "CHATGPT_CARD_DOMAIN": "https://example.com/app"},
		"no https":          {"CHATGPT_PATH": "/chatgpt", "CHATGPT_CARD_DOMAIN": "http://example.com"},
		"a domain in words": {"CHATGPT_PATH": "/chatgpt", "CHATGPT_CARD_DOMAIN": "example.com"},
	} {
		env["BKK_API_KEY"] = "k"
		if _, err := load(env); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
