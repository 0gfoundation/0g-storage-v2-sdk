package accountfake

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// newContractWorld is the world the golden answers are given in, as
// newWorld makes it: an org a of 10 USD, its admin p and p's storage key k,
// its service principal svc, and a sponsor of 50 USD. Each golden answer
// sets the rest up in a world of its own.
func newContractWorld(t *testing.T) world {
	t.Helper()
	return newWorld(t)
}

// golden is the golden answer account/testdata/contract/<name>, transcribed
// from the service's encoders at 49551b2f.
func golden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "testdata", "contract", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// transcribedLimits are the storage product's limits the golden answers were
// transcribed under: DefaultConfig's and the kv flag storage's entry still
// registered then. The golden answers are never changed to fit the fake.
func transcribedLimits() []Limit {
	return append(DefaultConfig().Limits, Limit{Name: "kv", Kind: "flag"})
}

// shape is the shape of body, one JSON document: the set of its paths, each
// with its value's kind (object, array, string, number, bool or null),
// "a.b[].c number", the elements of an array merged under "[]". A body that
// is not one JSON document fails the test.
func shape(t *testing.T, body []byte) map[string]bool {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	err := dec.Decode(&doc)
	if err == nil {
		if err = dec.Decode(new(any)); errors.Is(err, io.EOF) {
			err = nil
		} else if err == nil {
			err = errors.New("a second value after it")
		}
	}
	if err != nil {
		t.Fatalf("not one JSON document (%v): %s", err, body)
	}
	paths := map[string]bool{}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		kind := "null"
		switch v := v.(type) {
		case map[string]any:
			kind = "object"
			for name, field := range v {
				if path == "" {
					walk(name, field)
				} else {
					walk(path+"."+name, field)
				}
			}
		case []any:
			kind = "array"
			for _, elem := range v {
				walk(path+"[]", elem)
			}
		case string:
			kind = "string"
		case json.Number:
			kind = "number"
		case bool:
			kind = "bool"
		}
		if path != "" {
			paths[path+" "+kind] = true
		}
	}
	walk("", doc)
	return paths
}

// missing are the paths of shape a that shape b lacks, in order.
func missing(a, b map[string]bool) []string {
	var out []string
	for p := range a {
		if !b[p] {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// The fake answers in the service's shapes: set up for each golden answer
// of account/testdata/contract, transcribed from the service's encoders at
// 49551b2f, it answers the golden answer's status with JSON of its shape,
// the same paths each of the same kind. So no field is missing, added or
// written where the service leaves it out: left_micros of an unbounded
// scope, the sponsorship while no sponsor pays, reason and resets_at but on
// a stop, a key in a principal's bundle, the suspension of an account not
// suspended, a reason on a void's outcome, the head but on a 410. An
// array's elements merge into one shape, so a reason on a report's outcome
// other than a rejection, or a verdict or a clock on an event of another
// kind, keeps the shape; TestFakeAnswersEveryOutcomeInOneReport and
// TestFakeEmitsEveryChange catch those. The golden answers are never
// changed to fit the fake.
//
// RM-29: the key, principals and accounts answers are set up under the
// limits their golden answers were transcribed under.
func TestFakeAnswersHaveTheServiceShapes(t *testing.T) {
	for _, tc := range []struct {
		golden string
		status int
		answer func(t *testing.T, w world) *httptest.ResponseRecorder // the fake's, w set up as the golden answer's world
	}{
		{"key.json", http.StatusOK, func(t *testing.T, w world) *httptest.ResponseRecorder {
			w.f.SetProductLimits(transcribedLimits())
			w.f.SetSuspension(w.a, 1_800_000_000, 1_802_592_000)
			w.f.SetBudget(LevelKey, w.k, 400_000, 1_800_086_400)
			return raw(t, w.f, w.layout, http.MethodGet, "/v1/keys/"+w.keyAddr.Hex(), "")
		}},
		{"principals.json", http.StatusOK, func(t *testing.T, w world) *httptest.ResponseRecorder {
			w.f.SetProductLimits(transcribedLimits())
			return raw(t, w.f, w.layout, http.MethodPost, "/v1/principals:lookup", idsBody(w.svc))
		}},
		{"accounts.json", http.StatusOK, func(t *testing.T, w world) *httptest.ResponseRecorder {
			w.f.SetProductLimits(transcribedLimits())
			w.f.SetAccountStatus(w.a, "closing")
			w.f.SetEmailBound(w.a, false)
			return raw(t, w.f, w.layout, http.MethodPost, "/v1/accounts:lookup", idsBody(w.a))
		}},
		{"verdicts.json", http.StatusOK, func(t *testing.T, w world) *httptest.ResponseRecorder {
			w.f.Sponsor(w.sponsor, w.a, 3_000_000)
			w.f.SetBudget(LevelKey, w.k, 0, 1_800_086_400)
			return raw(t, w.f, w.layout, http.MethodPost, "/v1/verdicts", entriesBody(
				account.VerdictEntry{AccountID: w.a, PrincipalID: w.p, KeyID: w.k}, account.VerdictEntry{AccountID: unknownAccount}))
		}},
		{"usage.json", http.StatusOK, func(t *testing.T, w world) *httptest.ResponseRecorder {
			// Hot downloads of k under a key budget: the one entry they
			// touch, (a, p, k), has its verdict count k's scope, as
			// usage.json's does; held data, of no key, would not.
			w.f.SetBudget(LevelKey, w.k, 1_000_000, 0)
			applied, duplicate, held, collision, old := w.itemByKey(100_000), w.itemByKey(100_000), w.itemByKey(100_000),
				w.itemByKey(100_000), w.itemByKey(100_000)
			w.report(t, duplicate, collision) // applied, to be resent
			w.f.Hold(held.EventID)
			collision.QuantityMicros, collision.AmountMicros = 2*collision.QuantityMicros, 2*collision.AmountMicros
			old.WindowStart -= 8 * 86_400 // past max_item_age_secs, a week
			old.WindowEnd = old.WindowStart
			return raw(t, w.f, w.billing, http.MethodPost, "/v1/usage", itemsBody(applied, duplicate, held, collision, old))
		}},
		{"void.json", http.StatusOK, func(t *testing.T, w world) *httptest.ResponseRecorder {
			frozen, voided := w.itemByKey(100_000), w.itemByKey(100_000)
			w.report(t, frozen)
			w.f.FreezeCharges()
			w.report(t, voided)
			never := strings.Repeat("f", 64) // an id never kept
			return raw(t, w.f, w.billing, http.MethodPost, "/v1/usage:void", voidBody(voided.EventID, frozen.EventID, never))
		}},
		{"reclaim.json", http.StatusOK, func(t *testing.T, w world) *httptest.ResponseRecorder {
			w.f.SetPayConflict(w.a, true)
			return raw(t, w.f, w.layout, http.MethodPost, "/v1/reclaim:check", reclaimBody(w.a))
		}},
		{"feed.json", http.StatusOK, func(t *testing.T, w world) *httptest.ResponseRecorder {
			// a asked for by itself alone, by an account lookup: its
			// verdict event counts no principal and no key, as feed.json's.
			w.lookUp(t, w.a)
			w.f.RevokeKey(w.k)
			w.f.SetRole(w.p, "member")
			w.f.SetEmailBound(w.a, true)
			w.f.SetProductLimits(DefaultConfig().Limits)
			w.f.SetBalance(w.a, -1) // a verdict event, no_funds, and a suspension event: a's reclaim clock starts
			return w.feed(t, w.layout, 0)
		}},
		{"gone.json", http.StatusGone, func(t *testing.T, w world) *httptest.ResponseRecorder {
			w.churn(2)
			w.f.Prune(w.f.Head())
			return w.feed(t, w.layout, 0)
		}},
		{"error.json", http.StatusForbidden, func(t *testing.T, w world) *httptest.ResponseRecorder {
			return raw(t, w.f, w.layout, http.MethodPost, "/v1/usage", `{"items":[]}`)
		}},
	} {
		rec := tc.answer(t, newContractWorld(t))
		got, want := shape(t, rec.Body.Bytes()), shape(t, golden(t, tc.golden))
		if rec.Code != tc.status || !maps.Equal(got, want) {
			t.Errorf("%s: %d, lacking %q and adding %q; want %d, the golden shape\n%s", tc.golden, rec.Code,
				missing(want, got), missing(got, want), tc.status, rec.Body)
		}
	}
}
