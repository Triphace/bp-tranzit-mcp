// Package config reads the settings of the server from environment variables.
package config

import (
	"errors"
	"fmt"
	"iter"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Triphace/bp-tranzit-mcp/internal/netaddr"
)

// Config holds the settings. README.md describes them.
type Config struct {
	APIKey            string
	Port              int
	Path              string
	Paused            bool
	DailyLimit        int
	Collection        string // in Firestore, for the count of the day; none if empty
	RequestsPerMinute int
	CallsPerMinute    int
	CallsPerDay       int
	SharedPerMinute   int // tool calls of all people whom an assistant doesn't tell apart
	SharedPerDay      int
	GrokPerMinute     int // the same for Grok, for Muse and for Gemini
	GrokPerDay        int
	MusePerMinute     int
	MusePerDay        int
	GeminiPerMinute   int
	GeminiPerDay      int
	ChatGPT           []netip.Prefix // where ChatGPT calls from
	Claude            []netip.Prefix // where Claude calls from
	ChatGPTPath       string         // a second path, for ChatGPT only; none if empty
	ChatGPTCardDomain string
	Blocked           []netip.Prefix
	Origins           []string
	BehindProxy       bool
	MeasureUntil      string // the last day of the measurement, such as "2027-01-10"; none if empty
}

// path allows only characters that need no escaping, so that the path in the
// settings is the path in the address.
var path = regexp.MustCompile(`^(/[A-Za-z0-9_\-]+)+$`)

var origin = regexp.MustCompile(`^https?://[A-Za-z0-9.\-]+(:\d+)?$`)

// website is an address that ChatGPT takes as the domain of a card.
var website = regexp.MustCompile(`^https://[a-z0-9\-]+(\.[a-z0-9\-]+)+$`)

// claudeNetworks is where Claude calls from, as published on 2026-12-28:
// https://platform.claude.com/docs/en/api/ip-addresses
const claudeNetworks = "160.79.104.0/21,153.61.208.0/20"

var collection = regexp.MustCompile(`^[A-Za-z0-9_\-]{1,100}$`)

// Load reads the settings. getenv is usually os.Getenv.
func Load(getenv func(string) string) (*Config, error) {
	var errs []error
	number := func(name string, def, lo, hi int) int {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < lo || n > hi {
			errs = append(errs, fmt.Errorf("%s must be a whole number from %d to %d", name, lo, hi))
		}
		return n
	}
	flag := func(name string) bool {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return false
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s must be true or false", name))
		}
		return b
	}

	c := &Config{
		APIKey:            strings.TrimSpace(getenv("BKK_API_KEY")),
		Port:              number("PORT", 8080, 1, 65535),
		Path:              strings.TrimSpace(getenv("MCP_PATH")),
		Paused:            flag("PAUSED"),
		DailyLimit:        number("DAILY_REQUEST_LIMIT", 500, 1, 1_000_000),
		Collection:        strings.TrimSpace(getenv("FIRESTORE_COLLECTION")),
		RequestsPerMinute: number("CLIENT_REQUESTS_PER_MINUTE", 120, 1, 100_000),
		CallsPerMinute:    number("CLIENT_CALLS_PER_MINUTE", 20, 1, 100_000),
		CallsPerDay:       number("CLIENT_CALLS_PER_DAY", 200, 1, 1_000_000),
		SharedPerMinute:   number("SHARED_CALLS_PER_MINUTE", 60, 1, 100_000),
		SharedPerDay:      number("SHARED_CALLS_PER_DAY", 3000, 1, 1_000_000),
		GrokPerMinute:     number("GROK_CALLS_PER_MINUTE", 30, 1, 100_000),
		GrokPerDay:        number("GROK_CALLS_PER_DAY", 1000, 1, 1_000_000),
		MusePerMinute:     number("MUSE_CALLS_PER_MINUTE", 30, 1, 100_000),
		MusePerDay:        number("MUSE_CALLS_PER_DAY", 1000, 1, 1_000_000),
		GeminiPerMinute:   number("GEMINI_CALLS_PER_MINUTE", 30, 1, 100_000),
		GeminiPerDay:      number("GEMINI_CALLS_PER_DAY", 1000, 1, 1_000_000),
		ChatGPTPath:       strings.TrimSpace(getenv("CHATGPT_PATH")),
		ChatGPTCardDomain: strings.TrimSpace(getenv("CHATGPT_CARD_DOMAIN")),
		BehindProxy:       flag("BEHIND_PROXY"),
		MeasureUntil:      strings.TrimSpace(getenv("MEASURE_UNTIL")),
	}
	origins := getenv("ALLOWED_ORIGINS")
	if strings.TrimSpace(origins) == "" {
		origins = "https://claude.ai,https://chatgpt.com"
	}
	for v := range list(origins) {
		if !origin.MatchString(v) {
			errs = append(errs, errors.New("ALLOWED_ORIGINS must list websites such as https://example.com, without a path"))
			break
		}
		c.Origins = append(c.Origins, strings.ToLower(v))
	}
	networks := func(name, def string) (found []netip.Prefix) {
		text := getenv(name)
		if strings.TrimSpace(text) == "" {
			text = def
		}
		for v := range list(text) {
			p, err := netaddr.ParseNetwork(v)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s must list networks such as 203.0.113.0/24 or 2001:db8::/64", name))
				return nil
			}
			found = append(found, p)
		}
		return found
	}
	c.Blocked = networks("BLOCKED_NETWORKS", "")
	c.ChatGPT = networks("CHATGPT_NETWORKS", "")
	c.Claude = networks("CLAUDE_NETWORKS", claudeNetworks)
	if c.Collection != "" && !collection.MatchString(c.Collection) {
		errs = append(errs, errors.New("FIRESTORE_COLLECTION must be a name of letters, digits, - and _"))
	}
	if c.MeasureUntil != "" {
		if _, err := time.Parse(time.DateOnly, c.MeasureUntil); err != nil {
			errs = append(errs, errors.New("MEASURE_UNTIL must be a day such as 2027-01-10"))
		}
	}
	if c.APIKey == "" {
		errs = append(errs, errors.New("BKK_API_KEY is missing; get a key at https://opendata.bkk.hu"))
	}
	if c.Path == "" {
		c.Path = "/mcp"
	}
	if !path.MatchString(c.Path) || c.Path == "/health" {
		errs = append(errs, errors.New("MCP_PATH must look like /mcp, and can't be /health"))
	}
	if (c.ChatGPTPath == "") != (c.ChatGPTCardDomain == "") {
		errs = append(errs, errors.New("CHATGPT_PATH and CHATGPT_CARD_DOMAIN need each other"))
	}
	if c.ChatGPTPath != "" && (!path.MatchString(c.ChatGPTPath) || c.ChatGPTPath == "/health" || c.ChatGPTPath == c.Path) {
		errs = append(errs, errors.New("CHATGPT_PATH must look like /chatgpt, and can't be /health or MCP_PATH"))
	}
	if c.ChatGPTCardDomain != "" && !website.MatchString(c.ChatGPTCardDomain) {
		errs = append(errs, errors.New("CHATGPT_CARD_DOMAIN must be a website such as https://example.com, without a path"))
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return c, nil
}

// list splits at commas and spaces.
func list(v string) iter.Seq[string] {
	return strings.FieldsFuncSeq(v, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}
