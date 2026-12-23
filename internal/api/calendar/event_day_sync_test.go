// Pins icsInstantTypes to EVENT_DAY_KIND in
// web/components/calendar/event-day.ts (#3342): the ICS feed and the web app
// must agree on which event types are instants and which are calendar days.
// Pure-Go: it parses the TypeScript file, no database.
package calendar

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	eventDayBlock = regexp.MustCompile(`(?s)\bEVENT_DAY_KIND\b[^=]*=\s*\{(.*?)\n\};`)
	eventDayEntry = regexp.MustCompile(`^([a-z_]+):\s*"(calendar-day|instant)",?$`)
	tsLineComment = regexp.MustCompile(`//[^\n]*`)
)

// parseEventDayKinds returns EVENT_DAY_KIND as type -> "is an instant". Any
// line of the record in another shape is an error, so a rewrite of the
// TypeScript cannot slip past the comparison unparsed.
func parseEventDayKinds(src string) (map[string]bool, error) {
	block := eventDayBlock.FindStringSubmatch(src)
	if block == nil {
		return nil, fmt.Errorf("no EVENT_DAY_KIND = { ... }; block")
	}
	out := map[string]bool{}
	for _, line := range strings.Split(tsLineComment.ReplaceAllString(block[1], ""), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		m := eventDayEntry.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("unexpected EVENT_DAY_KIND line %q", line)
		}
		if _, dup := out[m[1]]; dup {
			return nil, fmt.Errorf("type %q appears twice", m[1])
		}
		out[m[1]] = m[2] == "instant"
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("EVENT_DAY_KIND is empty")
	}
	return out, nil
}

// checkEventDayKinds reports every way web disagrees with the event types and
// the instant split the server uses.
func checkEventDayKinds(web map[string]bool) []string {
	var problems []string
	for typ, instant := range web {
		if _, err := normalizeTypeFilter(typ); err != nil {
			problems = append(problems, fmt.Sprintf("web classifies %q, which is not an event type", typ))
		}
		if instant != icsInstantTypes[typ] {
			problems = append(problems, fmt.Sprintf("%q: instant is %v in event-day.ts, %v in ics.go", typ, instant, icsInstantTypes[typ]))
		}
	}
	for _, typ := range strings.Split(validEventTypes, ",") {
		if _, ok := web[typ]; !ok {
			problems = append(problems, fmt.Sprintf("event type %q is missing from event-day.ts", typ))
		}
	}
	for typ := range icsInstantTypes {
		if _, ok := web[typ]; !ok {
			problems = append(problems, fmt.Sprintf("instant type %q is missing from event-day.ts", typ))
		}
	}
	return problems
}

func readEventDayTS(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "web", "components", "calendar", "event-day.ts"))
	if err != nil {
		t.Fatalf("read event-day.ts: %v", err)
	}
	return string(raw)
}

func TestEventDayKinds_MatchICSInstantTypes(t *testing.T) {
	t.Parallel()
	web, err := parseEventDayKinds(readEventDayTS(t))
	if err != nil {
		t.Fatalf("parse event-day.ts: %v", err)
	}
	for _, p := range checkEventDayKinds(web) {
		t.Error(p)
	}
}

// The checker itself must fail on drift, or the test above proves nothing.
func TestCheckEventDayKinds_DetectsDrift(t *testing.T) {
	t.Parallel()
	good := readEventDayTS(t)
	cases := []struct {
		name, old, new  string
		parseErr, drift bool
	}{
		{name: "in sync"},
		{name: "day becomes instant", old: `audit: "calendar-day"`, new: `audit: "instant"`, drift: true},
		{name: "instant becomes day", old: `control: "instant"`, new: `control: "calendar-day"`, drift: true},
		{name: "type missing", old: `  audit: "calendar-day",`, new: "", drift: true},
		{name: "type unknown", old: `audit: "calendar-day"`, new: `audits: "calendar-day"`, drift: true},
		{name: "entry in another shape", old: `control: "instant"`, new: `control: INSTANT`, parseErr: true},
		{name: "record renamed", old: "EVENT_DAY_KIND: ", new: "DAY_KIND: ", parseErr: true},
	}
	for _, c := range cases {
		src := good
		if c.old != "" {
			if !strings.Contains(src, c.old) {
				t.Errorf("%s: %q not in event-day.ts", c.name, c.old)
				continue
			}
			src = strings.Replace(src, c.old, c.new, 1)
		}
		web, err := parseEventDayKinds(src)
		if (err != nil) != c.parseErr {
			t.Errorf("%s: parse err = %v, want err %v", c.name, err, c.parseErr)
			continue
		}
		if err != nil {
			continue
		}
		if got := len(checkEventDayKinds(web)) > 0; got != c.drift {
			t.Errorf("%s: drift reported = %v, want %v", c.name, got, c.drift)
		}
	}
}
