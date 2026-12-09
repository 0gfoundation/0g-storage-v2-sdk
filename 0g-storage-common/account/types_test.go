package account

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// readFixture is the golden answer testdata/contract/<name>, transcribed from
// the account service's encoders at 49551b2f.
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "contract", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// jsonEqual says whether a and b are each one JSON document, and the same one
// whatever the key order and spacing. Numbers compare by their digits, so no
// large integer is rounded.
func jsonEqual(a, b []byte) bool {
	decode := func(data []byte) (any, bool) {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var v any
		if dec.Decode(&v) != nil || !errors.Is(dec.Decode(new(any)), io.EOF) {
			return nil, false
		}
		return v, true
	}
	x, okX := decode(a)
	y, okY := decode(b)
	return okX && okY && reflect.DeepEqual(x, y)
}

// Each golden answer decodes strictly into its type and re-encodes to the
// same JSON. The fake answers with these types, so a field they drop, add, or
// write where the service leaves it out fails here.
func TestTypesDecodeTheServiceAnswers(t *testing.T) {
	// The answers as the service's routes wrap the types.
	type (
		keyAnswer struct {
			Bundle
			Cursor Cursor `json:"cursor"`
		}
		principalsAnswer struct {
			Principals []Bundle `json:"principals"`
			Cursor     Cursor   `json:"cursor"`
		}
		// An entry also carries the account level's bounds, which Entry
		// leaves out: storage reads none of them.
		accountsAnswer struct {
			Accounts []struct {
				Entry
				Limits map[string]int64 `json:"limits"`
			} `json:"accounts"`
			Cursor Cursor `json:"cursor"`
		}
		verdictsAnswer struct {
			Verdicts []Verdict `json:"verdicts"`
			Cursor   Cursor    `json:"cursor"`
		}
		reclaimAnswer struct {
			Reclaim Reclaim `json:"reclaim"`
		}
		feedAnswer struct {
			Events []Event `json:"events"`
			Cursor Cursor  `json:"cursor"`
		}
		goneAnswer struct {
			Error errorBody `json:"error"`
			Head  Cursor    `json:"head"`
		}
		errorAnswer struct {
			Error errorBody `json:"error"`
		}
	)
	wantOutcomes := func(t *testing.T, outcomes []Outcome, want ...string) {
		t.Helper()
		got := make([]string, len(outcomes))
		for i, o := range outcomes {
			got[i] = o.Outcome
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("outcomes %q, want %q", got, want)
		}
	}
	cases := []struct {
		fixture string
		answer  any                            // a pointer to the answer's type
		check   func(t *testing.T, answer any) // what else the answer says; nil: nothing
	}{
		{"verdicts.json", &verdictsAnswer{}, func(t *testing.T, answer any) {
			vs := answer.(*verdictsAnswer).Verdicts
			if len(vs) != 2 {
				t.Fatalf("%d verdicts, want 2", len(vs))
			}
			stop, unknown := vs[0], vs[1]
			if !stop.Found() || !stop.Stop() || stop.Reason != ReasonKeyBudget || stop.ResetsAt != 1_800_086_400 {
				t.Errorf("first verdict: Found %v, Stop %v, reason %q, resets at %d; want a key_budget stop resetting at 1800086400",
					stop.Found(), stop.Stop(), stop.Reason, stop.ResetsAt)
			}
			if s := stop.Scopes.Account; s == nil || s.LeftMicros != nil {
				t.Error("first verdict: the account scope is missing or bounded, want it unbounded")
			}
			if s := stop.Scopes.Key; s == nil || s.LeftMicros == nil || *s.LeftMicros != 0 {
				t.Error("first verdict: the key scope is missing or not at 0 left")
			}
			if stop.Scopes.Sponsorship == nil {
				t.Error("first verdict: no sponsorship scope")
			}
			if unknown.Found() || unknown.AccountID != unknownAccount {
				t.Errorf("second verdict: Found %v, account %q; want not found, naming %s", unknown.Found(), unknown.AccountID,
					unknownAccount)
			}
		}},
		{"key.json", &keyAnswer{}, func(t *testing.T, answer any) {
			if v := answer.(*keyAnswer).Verdict; v.Verdict != VerdictServe || v.Stop() {
				t.Errorf("verdict %q, Stop %v; want serve", v.Verdict, v.Stop())
			}
		}},
		{"principals.json", &principalsAnswer{}, nil},
		{"accounts.json", &accountsAnswer{}, func(t *testing.T, answer any) {
			if es := answer.(*accountsAnswer).Accounts; len(es) != 1 || es[0].Verdict.Reason != ReasonClosed {
				t.Errorf("entries %+v, want one stopped as closed", es)
			}
		}},
		{"usage.json", &ReportAnswer{}, func(t *testing.T, answer any) {
			a := answer.(*ReportAnswer)
			wantOutcomes(t, a.Outcomes, OutcomeApplied, OutcomeDuplicate, OutcomeHeld, OutcomeCollision, OutcomeRejected)
			if o := a.ByEventID()[strings.Repeat("e", 64)]; o.Outcome != OutcomeRejected || o.Reason != ReasonTooOld {
				t.Errorf("ByEventID()[eeee…] = %+v, want rejected too_old", o)
			}
			a.Outcomes[0].EventID = strings.ToUpper(a.Outcomes[0].EventID)
			if o := a.ByEventID()[strings.Repeat("a", 64)]; o.Outcome != OutcomeApplied {
				t.Errorf("ByEventID()[aaaa…] after answering AAAA… = %+v, want applied: keyed by the lowercase id", o)
			}
		}},
		{"void.json", &VoidAnswer{}, func(t *testing.T, answer any) {
			wantOutcomes(t, answer.(*VoidAnswer).Outcomes, OutcomeVoided, OutcomeFrozen, OutcomeNotFound)
		}},
		{"reclaim.json", &reclaimAnswer{}, func(t *testing.T, answer any) {
			if r := answer.(*reclaimAnswer).Reclaim; r != ReclaimNotNow {
				t.Errorf("reclaim %q, want not_now", r)
			}
		}},
		{"feed.json", &feedAnswer{}, func(t *testing.T, answer any) {
			events := answer.(*feedAnswer).Events
			var kinds []string
			for _, e := range events {
				kinds = append(kinds, e.Kind)
			}
			want := []string{KindKey, KindPrincipal, KindAccount, KindProduct, KindVerdict, KindSuspension}
			if !reflect.DeepEqual(kinds, want) {
				t.Fatalf("kinds %q, want %q", kinds, want)
			}
			if v := events[4].Verdict; v == nil || v.Reason != ReasonNoFunds {
				t.Errorf("the verdict event's verdict %+v, want a no_funds stop", v)
			}
		}},
		{"gone.json", &goneAnswer{}, nil},
		{"error.json", &errorAnswer{}, nil},
	}
	for _, c := range cases {
		t.Run(c.fixture, func(t *testing.T) {
			golden := readFixture(t, c.fixture)
			dec := json.NewDecoder(bytes.NewReader(golden))
			dec.DisallowUnknownFields()
			if err := dec.Decode(c.answer); err != nil {
				t.Fatalf("strict decode: %v", err)
			}
			again, err := json.Marshal(c.answer)
			if err != nil {
				t.Fatal(err)
			}
			if !jsonEqual(golden, again) {
				t.Errorf("re-encoded as\n%s\nwant\n%s", again, golden)
			}
			if c.check != nil {
				c.check(t, c.answer)
			}
		})
	}
}

// An item encodes only the service's item fields (productapi itemBody); one
// for held data names no key, so it sends no key_id.
func TestItemEncodesTheServiceFields(t *testing.T) {
	service := map[string]bool{}
	for _, f := range []string{"event_id", "window_start", "window_end", "account_id", "principal_id", "key_id", "sku",
		"unit", "quantity_micros", "rate_micros", "amount_micros", "provider_id", "provider_micros", "resource",
		"request_ref", "integrator_id"} {
		service[f] = true
	}
	b, err := json.Marshal(Item{EventID: "e", AccountID: "a", PrincipalID: "p", Resource: "files", SKU: "storage",
		Unit: "tib-hours"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	for f := range fields {
		if !service[f] {
			t.Errorf("%s: %q is not one of the service's item fields", b, f)
		}
	}
	if _, ok := fields["key_id"]; ok {
		t.Errorf("%s: key_id sent for an item of no key", b)
	}
	if fields["resource"] != "files" {
		t.Errorf("%s: resource %v, want files", b, fields["resource"])
	}
}

// An id is a UUID in its 36-character form, read in either case and kept in
// lowercase, as the service writes it; anything else is no id.
func TestCanonicalID(t *testing.T) {
	const id = "0f8e2b9c-4d1a-4e5f-9a3b-7c6d5e4f3a2b"
	for _, s := range []string{id, strings.ToUpper(id)} {
		if got, ok := CanonicalID(s); !ok || got != id {
			t.Errorf("CanonicalID(%q) = %q, %v; want %q", s, got, ok, id)
		}
	}
	for _, s := range []string{"", id[:35], id + "0", strings.ReplaceAll(id, "-", ""), "{" + id[1:35] + "}",
		strings.Replace(id, "-", "_", 1), strings.Replace(id, "0f", "0g", 1), "0x" + id[2:]} {
		if got, ok := CanonicalID(s); ok {
			t.Errorf("CanonicalID(%q) = %q, true; want no id", s, got)
		}
	}
}
