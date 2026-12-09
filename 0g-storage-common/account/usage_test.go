package account

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// hexID is the event id of 64 hex digits, each letter, as usage.json and
// void.json name their items.
func hexID(letter string) string { return strings.Repeat(letter, 64) }

// hexIDs are the hexID of each of letters, in order.
func hexIDs(letters string) []string {
	ids := make([]string, len(letters))
	for i := range letters {
		ids[i] = hexID(letters[i : i+1])
	}
	return ids
}

// fiveItems are the items usage.json answers, their event ids hexIDs("abcde"):
// hot downloads (resource "hot downloads", as storage bills them) by the
// fixtures' key K of principal P of account A, an hour each, so the one entry
// they touch is the verdict's.
func fiveItems() []Item {
	items := make([]Item, 5)
	for i, id := range hexIDs("abcde") {
		start := int64(1_800_000_000 + 3600*i)
		items[i] = Item{EventID: id, WindowStart: start, WindowEnd: start + 3600,
			AccountID: "0193a8f0-6c1e-7a00-8000-00000000000a", PrincipalID: "0193a8f0-6c1e-7a00-8000-00000000000c",
			KeyID: "0193a8f0-6c1e-7a00-8000-00000000000b", Resource: "hot downloads", SKU: "hot", Unit: "gib",
			QuantityMicros: 2_000_000, RateMicros: 50_000, AmountMicros: 100_000}
	}
	return items
}

// outcomesAnswer is an answer of outcome for the hexID of each of letters, in
// order: a void's, or a report's but for its verdicts and cursor.
func outcomesAnswer(outcome, letters string) string {
	list := make([]string, len(letters))
	for i, id := range hexIDs(letters) {
		list[i] = `{"event_id":"` + id + `","outcome":"` + outcome + `"}`
	}
	return `{"outcomes":[` + strings.Join(list, ",") + `]}`
}

// A report posts its items whole, in order, and answers an outcome per item,
// the fresh verdicts of the entries its kept items touched, and the cursor
// read before them.
func TestReportAnswersEachItem(t *testing.T) {
	srv, bodies := fixtureServerBodies(t, map[string]string{"/v1/usage": "usage.json"})
	items := fiveItems()
	a, err := clientOf(t, srv).Report(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	if a.Cursor != 4714 || len(a.Outcomes) != 5 || len(a.Verdicts) != 1 {
		t.Fatalf("cursor %d, %d outcomes, %d verdicts; want cursor 4714, 5 outcomes and 1 verdict", a.Cursor,
			len(a.Outcomes), len(a.Verdicts))
	}
	if o := a.Outcomes[3]; o.EventID != hexID("d") || o.Outcome != OutcomeCollision {
		t.Errorf("the fourth outcome %+v, want dddd… event_id_collision", o)
	}
	if o := a.ByEventID()[hexID("e")]; o.Outcome != OutcomeRejected || o.Reason != ReasonTooOld {
		t.Errorf("ByEventID()[eeee…] = %+v, want rejected too_old", o)
	}

	const start = `{"items":[{"event_id":"aaaa`
	posted := bodies()["/v1/usage"]
	if len(posted) != 1 || !strings.HasPrefix(posted[0], start) {
		t.Fatalf("posted %q, want one body starting %s", posted, start)
	}
	var sent struct {
		Items []Item `json:"items"`
	}
	dec := json.NewDecoder(strings.NewReader(posted[0]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sent); err != nil || !reflect.DeepEqual(sent.Items, items) {
		t.Errorf("posted %s (%v); want the five items, in order", posted[0], err)
	}
}

// An answer short of an outcome is refused, with no answer: each outcome is
// its item's by position.
func TestReportRefusesAShortAnswer(t *testing.T) {
	srv := scriptedJSON(t, http.StatusOK, outcomesAnswer(OutcomeApplied, "abcd"))
	a, err := clientOf(t, srv).Report(ctx, fiveItems())
	if !errors.Is(err, ErrMalformedAnswer) || errors.As(err, new(*Error)) || !reflect.DeepEqual(a, ReportAnswer{}) {
		t.Errorf("Report = %+v, %v; want no answer and ErrMalformedAnswer", a, err)
	}
}

// A void posts its event ids, in order, and answers an outcome per id.
func TestVoidAnswersEachID(t *testing.T) {
	srv, bodies := fixtureServerBodies(t, map[string]string{"/v1/usage:void": "void.json"})
	a, err := clientOf(t, srv).Void(ctx, hexIDs("abf"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range a.Outcomes {
		got = append(got, o.Outcome)
	}
	if want := []string{OutcomeVoided, OutcomeFrozen, OutcomeNotFound}; !reflect.DeepEqual(got, want) {
		t.Errorf("outcomes %q, want %q", got, want)
	}
	want := map[string][]string{"/v1/usage:void": {`{"event_ids":["` + hexID("a") + `","` + hexID("b") + `","` +
		hexID("f") + `"]}`}}
	if got := bodies(); !reflect.DeepEqual(got, want) {
		t.Errorf("posted %q, want %q", got, want)
	}
}

// A report or a void answered with an error is the answer's *Error, never
// ErrMalformedAnswer, with no answer: after a 5xx, a report is sent again.
func TestReportAndVoidPassOnAnErrorAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(*Client) (any, error)
	}{
		{"report", func(c *Client) (any, error) { return c.Report(ctx, fiveItems()) }},
		{"void", func(c *Client) (any, error) { return c.Void(ctx, hexIDs("abf")) }},
	} {
		srv := scriptedJSON(t, http.StatusServiceUnavailable, `{"error":{"code":"unavailable","message":"try again"}}`)
		got, err := tc.call(clientOf(t, srv))
		var e *Error
		if !errors.As(err, &e) || e.Status != http.StatusServiceUnavailable || errors.Is(err, ErrMalformedAnswer) ||
			!reflect.ValueOf(got).IsZero() {
			t.Errorf("a %s answered 503: %+v, %v; want no answer and its *Error", tc.name, got, err)
		}
	}
}

// Report and Void take an answer only when its outcomes name the event ids
// sent, one each, in order and ignoring case: by position, an outcome out of
// place would land on another item.
func TestReportAndVoidMatchEachIDInOrder(t *testing.T) {
	report := func(c *Client) (any, error) { return c.Report(ctx, fiveItems()) }
	void := func(c *Client) (any, error) { return c.Void(ctx, hexIDs("abf")) }
	for _, tc := range []struct {
		name   string
		call   func(*Client) (any, error)
		answer string
		ok     bool // the answer is taken
	}{
		{"a report answered no outcomes", report, `{}`, false},
		{"a report answered six outcomes for five items", report, outcomesAnswer(OutcomeApplied, "abcdef"), false},
		{"a report answered the second and third swapped", report, outcomesAnswer(OutcomeApplied, "acbde"), false},
		{"a report answered its ids in uppercase", report, outcomesAnswer(OutcomeApplied, "ABCDE"), true},
		{"a void answered two outcomes for three ids", void, outcomesAnswer(OutcomeVoided, "ab"), false},
		{"a void answered another id third", void, outcomesAnswer(OutcomeVoided, "abe"), false},
		{"a void answered its ids in uppercase", void, outcomesAnswer(OutcomeVoided, "ABF"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.call(clientOf(t, scriptedJSON(t, http.StatusOK, tc.answer)))
			zero := reflect.ValueOf(got).IsZero()
			switch {
			case tc.ok && (err != nil || zero):
				t.Errorf("= %+v, %v; want the answer taken", got, err)
			case !tc.ok && (!errors.Is(err, ErrMalformedAnswer) || !zero):
				t.Errorf("= %+v, %v; want no answer and ErrMalformedAnswer", got, err)
			}
		})
	}
}
