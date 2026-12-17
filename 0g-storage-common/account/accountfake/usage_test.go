package accountfake

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// day is the UTC midnight a day before the world's clock (2027-01-15): the
// day of the items the tests report.
const day = 1_799_971_200

// newEventID is a new event id: 64 random hex digits, as storage writes its
// ids.
func newEventID() string {
	var b [32]byte
	rand.Read(b[:]) // never fails: crypto/rand ends the program instead
	return hex.EncodeToString(b[:])
}

// item is a new item of held data by a's admin p, of no key, in resource
// files, over [start, end): quantity TiB-hours, in micros, at rate µ$ a
// TiB-hour, its amount account.Round's.
func (w world) item(start, end, quantity, rate int64) account.Item {
	amount, err := account.Round(quantity, rate)
	if err != nil {
		panic(err)
	}
	return account.Item{EventID: newEventID(), WindowStart: start, WindowEnd: end, AccountID: w.a, PrincipalID: w.p,
		Resource: "files", SKU: "storage", Unit: "tib-hours", QuantityMicros: quantity, RateMicros: rate, AmountMicros: amount}
}

// items are n new items, each w.item's of day's first hour: 1 TiB at
// 25 000 µ$.
func (w world) items(n int) []account.Item {
	out := make([]account.Item, n)
	for i := range out {
		out[i] = w.item(day, day+3600, 1_000_000, 25_000)
	}
	return out
}

// itemByKey is a new hot item of (a, p, k), the downloads of an instant at
// the fake's clock: 1 GiB at amount µ$, so amount.
func (w world) itemByKey(amount int64) account.Item {
	now := w.nowUnix()
	return account.Item{EventID: newEventID(), WindowStart: now, WindowEnd: now, AccountID: w.a, PrincipalID: w.p, KeyID: w.k,
		Resource: "hot downloads", SKU: "hot", Unit: "gib", QuantityMicros: 1_000_000, RateMicros: amount, AmountMicros: amount}
}

// entry is the entry w.item's items touch: (a, p).
func (w world) entry() account.VerdictEntry {
	return account.VerdictEntry{AccountID: w.a, PrincipalID: w.p}
}

// nowUnix is the fake's clock, in unix seconds.
func (w world) nowUnix() int64 { return w.f.now().Unix() }

// itemsBody is a report's body: items.
func itemsBody(items ...account.Item) string {
	b, _ := json.Marshal(map[string][]account.Item{"items": items})
	return string(b)
}

// report is billing's report of items, answered 200.
func (w world) report(t *testing.T, items ...account.Item) account.ReportAnswer {
	t.Helper()
	return w.reportBody(t, itemsBody(items...))
}

// reportBody is billing's report of body, answered 200.
func (w world) reportBody(t *testing.T, body string) account.ReportAnswer {
	t.Helper()
	var got account.ReportAnswer
	if status := call(t, w.f, w.billing, http.MethodPost, "/v1/usage", body, &got); status != http.StatusOK {
		t.Fatalf("report: %d", status)
	}
	return got
}

// bodiesOf is a report's body of items as the service's itemBody has them,
// the fields storage never sends included.
func bodiesOf(items ...itemBody) string {
	b, _ := json.Marshal(map[string][]itemBody{"items": items})
	return string(b)
}

// voidBody is a void's body naming ids.
func voidBody(ids ...string) string {
	b, _ := json.Marshal(map[string][]string{"event_ids": ids})
	return string(b)
}

// void is the outcomes of billing's void of ids, answered 200.
func (w world) void(t *testing.T, ids ...string) []account.Outcome {
	t.Helper()
	var got account.VoidAnswer
	if status := call(t, w.f, w.billing, http.MethodPost, "/v1/usage:void", voidBody(ids...), &got); status != http.StatusOK {
		t.Fatalf("void: %d", status)
	}
	return got.Outcomes
}

// items are n items of an account the fake does not know, each its own id.
func items(n int) []account.Item {
	out := make([]account.Item, n)
	for i := range out {
		out[i] = account.Item{EventID: newEventID(), AccountID: unknownAccount}
	}
	return out
}

// kinds are the outcomes of list, a rejection's with its reason.
func kinds(list []account.Outcome) []string {
	out := make([]string, len(list))
	for i, o := range list {
		out[i] = strings.TrimSpace(o.Outcome + " " + o.Reason)
	}
	return out
}

// checkDay is a UTC midnight: the day of the service's TestCheck.
const checkDay = 1_800_057_600

// goodItem is the service TestCheck's good(): a valid item, an hour of 2 GiB
// at 3 µ$ per GiB-hour.
func goodItem() itemBody {
	return itemBody{Item: account.Item{EventID: "e1", WindowStart: checkDay + 3600, WindowEnd: checkDay + 7200,
		AccountID: "a", PrincipalID: "p", SKU: "bytes", Unit: "gib-hours", QuantityMicros: 2_000_000, RateMicros: 3,
		AmountMicros: 6, Resource: "bucket-1"}}
}

// An item is checked as the service's check (internal/usage/validate.go at
// 49551b2f), its cases in the same order: the service's own cases
// (TestCheck and TestCheckWindows, validate_test.go), ported with their
// product's bounds (an item of at most 1 000 000 µ$ and 3600 s, a clock
// skew of 300 s, the SKUs bytes in gib-hours and tokens in tokens), then
// items with two faults, each rejected for the first.
func TestFakeCheckPassesTheServicesCases(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxItemMicros, cfg.MaxWindowSecs, cfg.MaxClockSkewSecs = 1_000_000, 3600, 300
	cfg.SKUs = []SKU{{Name: "bytes", Unit: "gib-hours"}, {Name: "tokens", Unit: "tokens"}}
	f := New(cfg)
	const day, now = checkDay, checkDay + 86400
	with := func(changes ...func(*itemBody)) itemBody {
		it := goodItem()
		for _, change := range changes {
			change(&it)
		}
		return it
	}
	money := func(quantity, rate, amount int64) func(*itemBody) {
		return func(it *itemBody) { it.QuantityMicros, it.RateMicros, it.AmountMicros = quantity, rate, amount }
	}
	window := func(start, end int64) func(*itemBody) {
		return func(it *itemBody) { it.WindowStart, it.WindowEnd = start, end }
	}
	eventID := func(n int) func(*itemBody) { return func(it *itemBody) { it.EventID = strings.Repeat("e", n) } }
	overflow, pastMax := money(math.MaxInt64, math.MaxInt64, 6), money(1_000_001_000_000, 1, 1_000_001)
	noSKU := func(it *itemBody) { it.SKU = "nope" }
	share := func(it *itemBody) { it.ProviderID, it.ProviderMicros = "x", 7 }
	for name, tc := range map[string]struct {
		item itemBody
		want string
	}{
		"good":                    {goodItem(), ""},
		"negative quantity":       {with(func(it *itemBody) { it.QuantityMicros = -1 }), account.ReasonBadItem},
		"negative provider":       {with(func(it *itemBody) { it.ProviderMicros = -1 }), account.ReasonBadItem},
		"start after end":         {with(func(it *itemBody) { it.WindowStart = it.WindowEnd + 1 }), account.ReasonBadItem},
		"overflow":                {with(overflow), account.ReasonOverflow},
		"amount 0":                {with(money(0, 3, 0)), ""},
		"amount off by 1":         {with(money(2_000_000, 3, 7)), ""},
		"amount off by 2":         {with(money(2_000_000, 3, 8)), account.ReasonAmountMismatch},
		"amount under by 1":       {with(money(2_000_000, 3, 5)), ""},
		"amount under by 2":       {with(money(2_000_000, 3, 4)), account.ReasonAmountMismatch},
		"provider past amount":    {with(share), account.ReasonOverProvider},
		"a share, no provider":    {with(func(it *itemBody) { it.ProviderMicros = 1 }), account.ReasonBadItem},
		"share past Pay's figure": {with(money(2_000_000, 3, 7), share), account.ReasonOverProvider},
		"Pay's figure past max":   {with(money(1_000_001_000_000, 1, 1_000_000)), account.ReasonOverItemMax},
		"past max_item_micros":    {with(pastMax), account.ReasonOverItemMax},
		"an unknown sku":          {with(noSKU), account.ReasonUnknownSKU},
		"another unit":            {with(func(it *itemBody) { it.Unit = "tokens" }), account.ReasonUnknownSKU},
		"an event id of 154":      {with(eventID(154)), ""},
		"an event id of 155":      {with(eventID(155)), account.ReasonEventIDTooLong},
		"no event id":             {with(eventID(0)), account.ReasonBadItem},
		"no account":              {with(func(it *itemBody) { it.AccountID = "" }), account.ReasonBadItem},
		"a provider id too long":  {with(func(it *itemBody) { it.ProviderID = strings.Repeat("x", 65) }), account.ReasonBadItem},
		"no resource":             {with(func(it *itemBody) { it.Resource = "" }), account.ReasonBadItem},
		"a resource of 128":       {with(func(it *itemBody) { it.Resource = strings.Repeat("r", 128) }), ""},
		"a resource of 129":       {with(func(it *itemBody) { it.Resource = strings.Repeat("r", 129) }), account.ReasonBadItem},
		"a resource with a tab":   {with(func(it *itemBody) { it.Resource = "bucket\t1" }), account.ReasonBadItem},
		"a resource with a NUL":   {with(func(it *itemBody) { it.Resource = "bucket\x001" }), account.ReasonBadItem},
		"a request_ref of 128":    {with(func(it *itemBody) { it.RequestRef = strings.Repeat("r", 128) }), ""},
		"a request_ref of 129":    {with(func(it *itemBody) { it.RequestRef = strings.Repeat("r", 129) }), account.ReasonBadItem},
		"an integrator of 64":     {with(func(it *itemBody) { it.IntegratorID = strings.Repeat("i", 64) }), ""},
		"an integrator of 65":     {with(func(it *itemBody) { it.IntegratorID = strings.Repeat("i", 65) }), account.ReasonBadItem},
		// The fields validate.go checks and its own tests leave out: each
		// field present, the ids, the SKU and the unit within their columns,
		// no rate or amount below 0, no window starting before 1970.
		"no principal":                  {with(func(it *itemBody) { it.PrincipalID = "" }), account.ReasonBadItem},
		"no sku":                        {with(func(it *itemBody) { it.SKU = "" }), account.ReasonBadItem},
		"no unit":                       {with(func(it *itemBody) { it.Unit = "" }), account.ReasonBadItem},
		"an event id with a tab":        {with(func(it *itemBody) { it.EventID = "e\t1" }), account.ReasonBadItem},
		"an account id of 36":           {with(func(it *itemBody) { it.AccountID = strings.Repeat("a", 36) }), ""},
		"an account id of 37":           {with(func(it *itemBody) { it.AccountID = strings.Repeat("a", 37) }), account.ReasonBadItem},
		"a principal id of 37":          {with(func(it *itemBody) { it.PrincipalID = strings.Repeat("p", 37) }), account.ReasonBadItem},
		"a key id of 37":                {with(func(it *itemBody) { it.KeyID = strings.Repeat("k", 37) }), account.ReasonBadItem},
		"a sku of 65":                   {with(func(it *itemBody) { it.SKU = strings.Repeat("s", 65) }), account.ReasonBadItem},
		"a unit of 33":                  {with(func(it *itemBody) { it.Unit = strings.Repeat("u", 33) }), account.ReasonBadItem},
		"a sku of 64":                   {with(func(it *itemBody) { it.SKU = strings.Repeat("s", 64) }), account.ReasonUnknownSKU},
		"a unit of 32":                  {with(func(it *itemBody) { it.Unit = strings.Repeat("u", 32) }), account.ReasonUnknownSKU},
		"a provider id of 64":           {with(func(it *itemBody) { it.ProviderID = strings.Repeat("x", 64) }), ""},
		"negative rate":                 {with(func(it *itemBody) { it.RateMicros = -1 }), account.ReasonBadItem},
		"negative amount":               {with(func(it *itemBody) { it.AmountMicros = -1 }), account.ReasonBadItem},
		"a window starting before 1970": {with(func(it *itemBody) { it.WindowStart = -1 }), account.ReasonBadItem},
		// TestCheckWindows: a window ending at midnight is in its day, one a
		// second past it crosses into the next; max_window_secs is taken, a
		// second longer not; ending max_clock_skew_secs ahead is taken, a
		// second further not; an item's age is not checked here.
		"to midnight":         {with(window(day+82800, day+86400)), ""},
		"past midnight":       {with(window(day+82800, day+86401)), account.ReasonCrossesDay},
		"an instant":          {with(window(day+7200, day+7200)), ""},
		"max_window_secs":     {with(window(day, day+3600)), ""},
		"a second longer":     {with(window(day, day+3601)), account.ReasonWindowTooLong},
		"two years old":       {with(window(day-730*86400, day-730*86400)), ""},
		"furthest ahead":      {with(window(now+300, now+300)), ""},
		"a second ahead more": {with(window(now+301, now+301)), account.ReasonInFuture},
		// Two faults: the first case failing answers.
		"no resource, an event id of 155":     {with(func(it *itemBody) { it.Resource = "" }, eventID(155)), account.ReasonBadItem},
		"an event id of 155, overflow":        {with(eventID(155), overflow), account.ReasonEventIDTooLong},
		"overflow, an unknown sku":            {with(overflow, noSKU), account.ReasonOverflow},
		"off by 2, past max_item_micros":      {with(money(1_000_001_000_000, 1, 1_000_003)), account.ReasonAmountMismatch},
		"past max_item_micros, past midnight": {with(pastMax, window(day+82800, day+86401)), account.ReasonOverItemMax},
		"past midnight, a second longer":      {with(window(day+82800, day+90001)), account.ReasonCrossesDay},
		"past midnight, ahead more":           {with(window(now-1, now+301)), account.ReasonCrossesDay},
		"a second longer, ahead more":         {with(window(now+1, now+3602)), account.ReasonWindowTooLong},
		"ahead more, an unknown sku":          {with(window(now+301, now+301), noSKU), account.ReasonInFuture},
	} {
		if got := f.check(tc.item, now); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// POST /v1/usage answers a report as productapi.report at 49551b2f does:
// an outcome per item, in order, each naming its item's event id, as sent;
// none is [], never null. An item is decoded strictly into the service's
// itemBody: a field it lacks is 400 invalid_json, and the fields storage
// never sends (provider_id, provider_micros, request_ref, integrator_id)
// are taken. More items than [billing] max_items_per_report (1000) is 400
// too_many_items, 1000 not; a key without usage is 403 missing_scope.
func TestFakeReportRoute(t *testing.T) {
	w := newWorld(t)
	if rec := raw(t, w.f, w.billing, http.MethodPost, "/v1/usage", `{"items":[]}`); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"outcomes":[]`) || !strings.Contains(rec.Body.String(), `"verdicts":[]`) {
		t.Errorf("no items: %d %s; want 200 with [] for both", rec.Code, rec.Body)
	}
	list := w.items(3)
	list[1].Resource = ""
	list[2].EventID = strings.ToUpper(list[2].EventID)
	got := w.report(t, list...)
	if want := []string{account.OutcomeApplied, "rejected bad_item", account.OutcomeApplied}; !reflect.DeepEqual(kinds(got.Outcomes), want) {
		t.Errorf("three items, the second without a resource: %q; want %q", kinds(got.Outcomes), want)
	}
	for i, it := range list {
		if got.Outcomes[i].EventID != it.EventID {
			t.Errorf("outcome %d names %s; want %s, as sent", i, got.Outcomes[i].EventID, it.EventID)
		}
	}
	provider := strings.Replace(itemsBody(w.items(1)...), `"resource":`,
		`"provider_id":"x","provider_micros":1,"request_ref":"r","integrator_id":"i","resource":`, 1)
	for _, tc := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"an item's field the service lacks", strings.Replace(itemsBody(w.items(1)...), `"resource":`, `"extra":1,"resource":`, 1),
			http.StatusBadRequest, "invalid_json"},
		{"the fields storage never sends", provider, http.StatusOK, ""},
		{"1001 items", itemsBody(items(1001)...), http.StatusBadRequest, "too_many_items"},
	} {
		if rec := raw(t, w.f, w.billing, http.MethodPost, "/v1/usage", tc.body); rec.Code != tc.status || errCode(rec) != tc.code {
			t.Errorf("%s: %d %.200s; want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	if all := w.report(t, w.items(1000)...); len(all.Outcomes) != 1000 || all.Outcomes[999].Outcome != account.OutcomeApplied {
		t.Errorf("1000 items: %d outcomes; want 1000, each applied", len(all.Outcomes))
	}
	if rec := raw(t, w.f, w.layout, http.MethodPost, "/v1/usage", itemsBody(w.items(1)...)); rec.Code != http.StatusForbidden ||
		errCode(rec) != "missing_scope" {
		t.Errorf("the layout's key: %d %s; want 403 missing_scope", rec.Code, rec.Body)
	}
	var usageOnly account.ReportAnswer
	if status := call(t, w.f, w.billingUsageOnly, http.MethodPost, "/v1/usage", itemsBody(w.items(1)...), &usageOnly); status != http.StatusOK {
		t.Errorf("a key holding usage alone: %d; want 200", status)
	}
}

// A report's verdicts are the fresh verdicts of the entries of the items it
// kept, each given once, in order, as productapi's touched has them (a
// rejected item's entry is not among them), with the cursor read before
// them.
func TestFakeReportVerdicts(t *testing.T) {
	w := newWorld(t)
	w.f.SetEmailBound(w.a, true) // an event: a cursor above 0
	x, y, z := w.itemByKey(100), w.item(day, day+3600, 1_000_000, 25_000), w.itemByKey(200)
	bad := w.item(day, day+3600, 1_000_000, 25_000)
	bad.PrincipalID, bad.Resource = w.svc, ""
	got := w.report(t, x, y, z, bad)
	byKey := account.VerdictEntry{AccountID: w.a, PrincipalID: w.p, KeyID: w.k}
	if len(got.Verdicts) != 2 || got.Verdicts[0].VerdictEntry != byKey || got.Verdicts[1].VerdictEntry != w.entry() ||
		got.Verdicts[0].Stop() || got.Verdicts[0].Product != "storage" || got.Cursor != 1 || got.Cursor != w.f.Head() {
		t.Errorf("[x, y, z, bad]: verdicts %s, cursor %d; want (a, p, k)'s and (a, p)'s, serving, cursor %d", js(got.Verdicts),
			got.Cursor, w.f.Head())
	}
}

// An item is checked as the service checks it, with storage's bounds
// (max_item_micros 100 000 000, max_window_secs 86 400) and SKUs, the two of
// DefaultConfig, name and unit together (spec §8.1): a valid item, day's first
// hour of 1 TiB at 25 000 µ$ a TiB-hour in resource files, is applied, and
// so is each item at the edge of a check, each under a new event id; one
// past it is rejected with the check's reason, and its entry gets no
// verdict. A new id's age and account are checked once it is looked up: a
// window ended more than max_item_age_secs (604 800 s) before the clock is
// too_old; an account the fake does not know unknown_account, while a
// closed account's usage is applied.
func TestFakeChecksItemsAsTheService(t *testing.T) {
	w := newWorldWith(t, func(c *Config) { c.MaxWindowSecs = 86_400 })
	now := w.nowUnix()
	valid := func(change func(*account.Item)) account.Item {
		it := w.item(day, day+3600, 1_000_000, 25_000)
		change(&it)
		return it
	}
	window := func(start, end int64) func(*account.Item) {
		return func(it *account.Item) { it.WindowStart, it.WindowEnd = start, end }
	}
	money := func(quantity, rate, amount int64) func(*account.Item) {
		return func(it *account.Item) { it.QuantityMicros, it.RateMicros, it.AmountMicros = quantity, rate, amount }
	}
	sku := func(name, unit string) func(*account.Item) {
		return func(it *account.Item) { it.SKU, it.Unit = name, unit }
	}
	const applied = account.OutcomeApplied
	for _, tc := range []struct {
		name string
		item account.Item
		want string
	}{
		{"valid", valid(func(*account.Item) {}), applied},
		{"a resource of 128 bytes", valid(func(it *account.Item) { it.Resource = strings.Repeat("r", 128) }), applied},
		{"a resource of 129 bytes", valid(func(it *account.Item) { it.Resource = strings.Repeat("r", 129) }), "rejected bad_item"},
		{"a resource holding a control character", valid(func(it *account.Item) { it.Resource = "stream ab\x01" }), "rejected bad_item"},
		{"no resource", valid(func(it *account.Item) { it.Resource = "" }), "rejected bad_item"},
		{"an event id of 154 bytes", valid(func(it *account.Item) { it.EventID = strings.Repeat("e", 154) }), applied},
		{"an event id of 155 bytes", valid(func(it *account.Item) { it.EventID = strings.Repeat("e", 155) }), "rejected event_id_too_long"},
		{"an amount 1 over", valid(money(1_000_000, 25_000, 25_001)), applied},
		{"an amount 2 over", valid(money(1_000_000, 25_000, 25_002)), "rejected amount_mismatch"},
		{"an amount 1 under", valid(money(1_000_000, 25_000, 24_999)), applied},
		{"an amount 2 under", valid(money(1_000_000, 25_000, 24_998)), "rejected amount_mismatch"},
		{"quantity × rate past 64 bits", valid(money(math.MaxInt64, math.MaxInt64, 0)), "rejected overflow"},
		{"the whole day, to the next midnight", valid(window(day, day+86_400)), applied},
		{"over midnight", valid(window(day-1, day+1)), "rejected crosses_day"},
		{"at max_item_micros", valid(money(1_000_000, 100_000_000, 100_000_000)), applied},
		{"past max_item_micros", valid(money(1_000_000, 100_000_001, 100_000_001)), "rejected over_item_max"},
		{"hot in gib", valid(sku("hot", "gib")), applied},
		{"storage in gib", valid(sku("storage", "gib")), "rejected unknown_sku"},
		{"egress", valid(sku("egress", "tib-hours")), "rejected unknown_sku"},
		{"an unknown account", valid(func(it *account.Item) { it.AccountID = unknownAccount }), "rejected unknown_account"},
		{"ended max_item_age_secs before the clock", valid(window(now-604_800-3600, now-604_800)), applied},
		{"ended a second before that", valid(window(now-604_800-3601, now-604_801)), "rejected too_old"},
		{"day − 8 × 86 400 to +3600", valid(window(day-8*86_400, day-8*86_400+3600)), "rejected too_old"},
		{"ending 300 s after the clock", valid(window(now, now+300)), applied},
		{"ending 301 s after the clock", valid(window(now, now+301)), "rejected in_future"},
	} {
		got := w.report(t, tc.item)
		if kinds(got.Outcomes)[0] != tc.want || len(got.Verdicts) == 1 != (tc.want == applied) {
			t.Errorf("%s: %q with %d verdicts; want %q, a verdict only if applied", tc.name, kinds(got.Outcomes), len(got.Verdicts),
				tc.want)
		}
	}
	w.f.SetAccountStatus(w.a, "closed")
	if got := w.report(t, valid(func(*account.Item) {})); kinds(got.Outcomes)[0] != applied {
		t.Errorf("a closed account's item: %q; want applied", kinds(got.Outcomes))
	}
}

// A collision is kept nowhere, so its entry is not touched: a kept id resent
// alone under another account answers event_id_collision and no verdict, as
// productapi's touched at 49551b2f leaves it out.
func TestFakeReportLeavesACollisionsEntryOut(t *testing.T) {
	w := newWorld(t)
	kept := w.item(day, day+3600, 1_000_000, 25_000)
	w.report(t, kept)
	resent := kept
	resent.AccountID = w.sponsor
	if got := w.report(t, resent); len(got.Outcomes) != 1 || got.Outcomes[0].Outcome != account.OutcomeCollision ||
		len(got.Verdicts) != 0 {
		t.Errorf("a kept id resent alone under another account: %+v; want event_id_collision and no verdicts", got)
	}
}

// A kept id is answered as kept (usage.resent at 49551b2f), ids compared
// ignoring case and at any age: duplicate while the fields Pay charges by
// or takes unchanged are the same (the account, the SKU, the unit, the
// quantity, rate and amount, the provider and its share, request_ref and
// integrator_id), whatever the rest (the window, the principal, the key,
// the resource, which stays as first reported); event_id_collision when one
// differs, before any check of its account. In one report, an item under an
// id kept by an earlier one is answered as kept. A rejected item is kept
// nowhere, so resent fixed it is applied. Items are the items kept, each
// once, in arrival order, as first reported.
func TestFakeKeptIDsAnswerAsKept(t *testing.T) {
	w := newWorldWith(t, func(c *Config) {
		c.SKUs = append(c.SKUs, SKU{Name: "storage", Unit: "gib-hours"}, SKU{Name: "archive", Unit: "tib-hours"})
	})
	kept := w.item(day, day+3600, 1_000_000, 25_000)
	paid := itemBody{Item: w.item(day, day+3600, 1_000_000, 25_000), ProviderID: "x", ProviderMicros: 1, RequestRef: "r",
		IntegratorID: "i"}
	w.report(t, kept)
	w.reportBody(t, bodiesOf(paid))
	resend := func(change func(*account.Item)) account.Item { it := kept; change(&it); return it }
	money := func(quantity, rate, amount int64) func(*account.Item) {
		return func(it *account.Item) { it.QuantityMicros, it.RateMicros, it.AmountMicros = quantity, rate, amount }
	}
	const duplicate, collision = account.OutcomeDuplicate, account.OutcomeCollision
	for _, tc := range []struct {
		name string
		item account.Item
		want string
	}{
		{"the same", kept, duplicate},
		{"its id in uppercase", resend(func(it *account.Item) { it.EventID = strings.ToUpper(it.EventID) }), duplicate},
		{"another window", resend(func(it *account.Item) { it.WindowStart, it.WindowEnd = day+3600, day+7200 }), duplicate},
		{"another principal", resend(func(it *account.Item) { it.PrincipalID = w.svc }), duplicate},
		{"a key", resend(func(it *account.Item) { it.KeyID = w.k }), duplicate},
		{"another resource", resend(func(it *account.Item) { it.Resource = "stream 0123abcd s" }), duplicate},
		{"another account", resend(func(it *account.Item) { it.AccountID = w.sponsor }), collision},
		{"an unknown account", resend(func(it *account.Item) { it.AccountID = unknownAccount }), collision},
		{"another SKU", resend(func(it *account.Item) { it.SKU = "archive" }), collision},
		{"another unit", resend(func(it *account.Item) { it.Unit = "gib-hours" }), collision},
		{"another quantity, the amount within 1", resend(money(1_000_040, 25_000, 25_000)), collision},
		{"another rate, the amount within 1", resend(money(1_000_000, 25_001, 25_000)), collision},
		{"an amount 1 over", resend(money(1_000_000, 25_000, 25_001)), collision},
	} {
		if got := w.report(t, tc.item); kinds(got.Outcomes)[0] != tc.want || got.Outcomes[0].EventID != tc.item.EventID {
			t.Errorf("%s: %+v; want %s, naming the id as sent", tc.name, got.Outcomes, tc.want)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*itemBody)
		want   string
	}{
		{"the same, with its provider", func(*itemBody) {}, duplicate},
		{"another provider", func(b *itemBody) { b.ProviderID = "y" }, collision},
		{"another share", func(b *itemBody) { b.ProviderMicros = 2 }, collision},
		{"another request_ref", func(b *itemBody) { b.RequestRef = "s" }, collision},
		{"another integrator_id", func(b *itemBody) { b.IntegratorID = "j" }, collision},
	} {
		b := paid
		tc.change(&b)
		if got := w.reportBody(t, bodiesOf(b)); kinds(got.Outcomes)[0] != tc.want {
			t.Errorf("%s: %q; want %s", tc.name, kinds(got.Outcomes), tc.want)
		}
	}
	x, y, fixed := w.item(day, day+3600, 1_000_000, 25_000), w.item(day, day+3600, 1_000_000, 25_000), w.items(1)[0]
	y2 := y
	y2.AmountMicros++
	fixed.Resource = ""
	want := []string{account.OutcomeApplied, duplicate, account.OutcomeApplied, collision, "rejected bad_item"}
	if got := w.report(t, x, x, y, y2, fixed); !reflect.DeepEqual(kinds(got.Outcomes), want) {
		t.Errorf("[x, x, y, y with another amount, an item without a resource]: %q; want %q", kinds(got.Outcomes), want)
	}
	fixed.Resource = "files"
	if got := w.report(t, fixed); kinds(got.Outcomes)[0] != account.OutcomeApplied {
		t.Errorf("the rejected item resent fixed: %q; want applied", kinds(got.Outcomes))
	}
	w.advance(8 * 24 * time.Hour)
	want = []string{duplicate, duplicate, "rejected too_old"}
	if got := w.report(t, kept, fixed, w.item(day, day+3600, 1_000_000, 25_000)); !reflect.DeepEqual(kinds(got.Outcomes), want) {
		t.Errorf("8 days on, [kept, fixed, a new item of day]: %q; want %q", kinds(got.Outcomes), want)
	}
	if got, want := w.f.Items(), []account.Item{kept, paid.Item, x, y, fixed}; !reflect.DeepEqual(got, want) {
		t.Errorf("Items: %+v; want %+v", got, want)
	}
}

// One report answers every outcome, item by item, in order: a new item
// applied; a kept id duplicate, ignoring case and at any age; one held on
// demand held; a kept id with other money event_id_collision; one rejected
// on demand rejected, with its reason. Its verdicts are the one entry its
// items touch, with the cursor read before them, and the items kept are
// those first applied or held, in arrival order.
func TestFakeAnswersEveryOutcomeInOneReport(t *testing.T) {
	w := newWorld(t)
	w.f.SetEmailBound(w.a, true) // an event: a cursor above 0
	list := w.items(5)
	a, b, c, d, e := list[0], list[1], list[2], list[3], list[4]
	w.report(t, b, d)
	w.f.Hold(c.EventID)
	w.f.Reject(e.EventID, account.ReasonBadItem)
	d2 := d
	d2.QuantityMicros, d2.AmountMicros = 2*d.QuantityMicros, 2*d.AmountMicros
	got := w.report(t, a, b, c, d2, e)
	want := []string{account.OutcomeApplied, account.OutcomeDuplicate, account.OutcomeHeld, account.OutcomeCollision, "rejected bad_item"}
	if !reflect.DeepEqual(kinds(got.Outcomes), want) || len(got.Verdicts) != 1 || got.Verdicts[0].VerdictEntry != w.entry() ||
		got.Cursor != w.f.Head() || got.Cursor != 1 {
		t.Errorf("[a, b, c, d', e]: %q, verdicts %s, cursor %d; want %q, (a, p)'s alone, cursor %d", kinds(got.Outcomes),
			js(got.Verdicts), got.Cursor, want, w.f.Head())
	}
	upper := a
	upper.EventID = strings.ToUpper(a.EventID)
	if got := w.report(t, upper); kinds(got.Outcomes)[0] != account.OutcomeDuplicate || got.Outcomes[0].EventID != upper.EventID {
		t.Errorf("a's id in uppercase: %+v; want duplicate, naming the id as sent", got.Outcomes)
	}
	w.advance(8 * 24 * time.Hour)
	if got := w.report(t, b); kinds(got.Outcomes)[0] != account.OutcomeDuplicate {
		t.Errorf("b 8 days later: %q; want duplicate", kinds(got.Outcomes))
	}
	if got, want := w.f.Items(), []account.Item{b, d, a, c}; !reflect.DeepEqual(got, want) {
		t.Errorf("Items: %+v; want b, d, a, c", got)
	}
}

// Hold holds an item as an ingest cap does at the service, its id compared
// ignoring case: kept when reported, it is held, and resent it is held
// again, or a collision with other money, until Release applies it, from
// when it answers duplicate; released before it is reported, it is applied
// when it is.
func TestFakeHoldsOnDemand(t *testing.T) {
	w := newWorld(t)
	list := w.items(2)
	held, early := list[0], list[1]
	w.f.Hold(strings.ToUpper(held.EventID))
	w.f.Hold(early.EventID)
	w.f.Release(early.EventID)
	other := held
	other.AmountMicros++
	want := []string{account.OutcomeHeld, account.OutcomeApplied, account.OutcomeHeld, account.OutcomeCollision}
	if got := w.report(t, held, early, held, other); !reflect.DeepEqual(kinds(got.Outcomes), want) {
		t.Errorf("[held, early, held, held with another amount]: %q; want %q", kinds(got.Outcomes), want)
	}
	w.f.Release(strings.ToUpper(held.EventID))
	if got := w.report(t, held); kinds(got.Outcomes)[0] != account.OutcomeDuplicate {
		t.Errorf("released, held: %q; want duplicate", kinds(got.Outcomes))
	}
}

// Reject rejects an item's reports with its reason, its id compared
// ignoring case, before the id is looked up, so a kept id's too, keeping
// nothing, until Reject with "".
func TestFakeRejectsOnDemand(t *testing.T) {
	w := newWorld(t)
	list := w.items(2)
	rejected, kept := list[0], list[1]
	w.report(t, kept)
	w.f.Reject(strings.ToUpper(rejected.EventID), account.ReasonOverItemMax)
	w.f.Reject(kept.EventID, account.ReasonTooOld)
	upperKept := kept
	upperKept.EventID = strings.ToUpper(kept.EventID)
	want := []string{"rejected over_item_max", "rejected too_old", "rejected over_item_max"}
	if got := w.report(t, rejected, upperKept, rejected); !reflect.DeepEqual(kinds(got.Outcomes), want) {
		t.Errorf("[rejected, kept in uppercase, rejected]: %q; want %q", kinds(got.Outcomes), want)
	}
	w.f.Reject(strings.ToUpper(rejected.EventID), "")
	w.f.Reject(kept.EventID, "")
	want = []string{account.OutcomeApplied, account.OutcomeDuplicate}
	if got := w.report(t, rejected, kept); !reflect.DeepEqual(kinds(got.Outcomes), want) {
		t.Errorf("cleared, [rejected, kept]: %q; want %q", kinds(got.Outcomes), want)
	}
}

// The usage controls panic on a test's mistake, changing nothing: Hold of
// an item kept and not held, Release of an id neither held nor kept held,
// Reject with a reason that is none of the service's twelve.
func TestFakeUsageControlsPanicOnMistakes(t *testing.T) {
	w := newWorld(t)
	applied := w.items(1)[0]
	w.report(t, applied)
	for name, control := range map[string]func(){
		"an applied item held":    func() { w.f.Hold(applied.EventID) },
		"an applied item freed":   func() { w.f.Release(applied.EventID) },
		"an unknown id released":  func() { w.f.Release(newEventID()) },
		"a reason not the twelve": func() { w.f.Reject(applied.EventID, "bad-item") },
	} {
		if !panics(control) {
			t.Errorf("%s: no panic", name)
		}
	}
	if got := w.report(t, applied); kinds(got.Outcomes)[0] != account.OutcomeDuplicate {
		t.Errorf("the applied item after the refused controls: %q; want duplicate", kinds(got.Outcomes))
	}
}

// Applied usage is spend (usage.spend at 49551b2f): an item's amount counts
// toward its payer's live balance and its key's budget, as the report's
// verdict and the next lookup show; a held item counts nowhere until
// released, then once.
func TestFakeSpendMovesTheVerdict(t *testing.T) {
	w := newWorld(t) // a's balance 10 000 000
	w.f.SetBudget(LevelKey, w.k, 400_000, 0)
	check := func(name string, v account.Verdict, keyLeft, live int64) {
		t.Helper()
		if v.Scopes.Key == nil || v.Scopes.Key.LeftMicros == nil || *v.Scopes.Key.LeftMicros != keyLeft || v.LiveMicros != live {
			t.Errorf("%s: key scope %s, live %d; want key left %d, live %d", name, js(v.Scopes.Key), v.LiveMicros, keyLeft, live)
		}
	}
	got := w.report(t, w.itemByKey(300_000))
	check("a 300 000 item of k, the report's verdict", got.Verdicts[0], 100_000, 9_700_000)
	check("a 300 000 item of k, the key lookup's", w.keyBundle(t).Verdict, 100_000, 9_700_000)
	held := w.itemByKey(50_000)
	w.f.Hold(held.EventID)
	if got = w.report(t, held); kinds(got.Outcomes)[0] != account.OutcomeHeld {
		t.Fatalf("a held item: %q; want held", kinds(got.Outcomes))
	}
	check("a held 50 000 item of k", got.Verdicts[0], 100_000, 9_700_000)
	w.f.Release(held.EventID)
	check("released", w.keyBundle(t).Verdict, 50_000, 9_650_000)
	if got = w.report(t, held); kinds(got.Outcomes)[0] != account.OutcomeDuplicate {
		t.Errorf("released, reported again: %q; want duplicate", kinds(got.Outcomes))
	}
	check("released, reported again", got.Verdicts[0], 50_000, 9_650_000)
}

// An applied item counts in every scope it touches (usage.spend at
// 49551b2f): its payer's live balance and the budgets of its account, and
// of its principal and key when they are the account's: a writer from
// another account counts toward the account alone. A balance or a budget
// set counts the usage applied after it.
func TestFakeSpendCountsInEveryScope(t *testing.T) {
	w := newWorld(t) // a's balance 10 000 000
	var lookup principalsAnswer
	if status := call(t, w.f, w.layout, http.MethodPost, "/v1/principals:lookup", idsBody(w.p2), &lookup); status != http.StatusOK {
		t.Fatalf("p2's lookup: %d", status)
	}
	foreign := account.VerdictEntry{AccountID: lookup.Principals[0].Account.ID, PrincipalID: w.p2, KeyID: w.k2}
	for level, b := range map[Level]struct {
		id     string
		micros int64
	}{LevelAccount: {w.a, 1_000_000}, LevelPrincipal: {w.p, 900_000}, LevelKey: {w.k, 800_000}} {
		w.f.SetBudget(level, b.id, b.micros, 0)
	}
	w.f.SetBudget(LevelPrincipal, w.p2, 700_000, 0)
	w.f.SetBudget(LevelKey, w.k2, 600_000, 0)
	byWriter, byForeignKey := w.itemByKey(10_000), w.itemByKey(20_000)
	byWriter.PrincipalID, byWriter.KeyID, byForeignKey.KeyID = w.p2, w.k2, w.k2
	w.report(t, w.itemByKey(1_000), w.item(day, day+3600, 4_000_000, 25_000), byWriter, byForeignKey)
	left := func(s *account.Scope) int64 { return *s.LeftMicros }
	// a: 1000 + 100 000 + 10 000 + 20 000; p: 1000 + 100 000 + 20 000; k: 1000.
	if v := w.keyBundle(t).Verdict; v.LiveMicros != 9_869_000 || left(v.Scopes.Account) != 869_000 ||
		left(v.Scopes.Principal) != 779_000 || left(v.Scopes.Key) != 799_000 {
		t.Errorf("(a, p, k): live %d, scopes %s; want live 9869000, left 869000, 779000, 799000", v.LiveMicros, js(v.Scopes))
	}
	if v := w.verdicts(t, foreign)[0]; left(v.Scopes.Principal) != 700_000 || left(v.Scopes.Key) != 600_000 {
		t.Errorf("p2 and k2, another account's: scopes %s; want left 700000, 600000", js(v.Scopes))
	}
	w.f.SetBudget(LevelAccount, w.a, 500_000, 0)
	w.f.SetBalance(w.a, 2_000_000)
	w.report(t, w.itemByKey(1_000))
	if v := w.keyBundle(t).Verdict; v.LiveMicros != 1_999_000 || left(v.Scopes.Account) != 499_000 || left(v.Scopes.Key) != 798_000 {
		t.Errorf("a budget and a balance set, then an item of 1000: live %d, scopes %s; want 1999000, account left 499000, "+
			"key 798000", v.LiveMicros, js(v.Scopes))
	}
}

// A sponsor pays for its beneficiary's items whose window starts while the
// sponsorship covers the account, from Sponsor to EndSponsorship
// (sponsorships.CoverIn at 49551b2f), ended since or not: they count toward
// the sponsor's live balance and the sponsorship's cap, and the account's
// budget as ever; an item of a window before the sponsorship is the
// account's, and so is one while only another account is sponsored. A cap
// spent stops the beneficiary with sponsor_cap.
func TestFakeSponsorPaysForItsWindows(t *testing.T) {
	w := newWorld(t) // a's balance 10 000 000, the sponsor's 50 000 000
	w.f.SetBudget(LevelAccount, w.a, 5_000_000, 0)
	other, start := w.f.Sponsor(w.sponsor, w.f.Account("org"), 1_000_000), w.nowUnix()
	w.report(t, w.item(start, start, 4_000_000, 25_000)) // 100 000
	if v := w.accountEntry(t).Verdict; v.PayerID != w.a || v.LiveMicros != 9_900_000 {
		t.Errorf("another account sponsored: payer %s, live %d; want a, 9900000", v.PayerID, v.LiveMicros)
	}
	w.f.EndSponsorship(other)
	sp := w.f.Sponsor(w.sponsor, w.a, 3_000_000)
	w.report(t, w.item(start, start, 40_000_000, 25_000), w.item(day, day+3600, 4_000_000, 25_000)) // 1 000 000, 100 000
	v := w.accountEntry(t).Verdict
	if v.PayerID != w.sponsor || v.LiveMicros != 49_000_000 || *v.Scopes.Sponsorship.LeftMicros != 2_000_000 ||
		*v.Scopes.Account.LeftMicros != 3_800_000 {
		t.Errorf("sponsored: payer %s, live %d, scopes %s; want the sponsor, 49000000, sponsorship left 2000000, account 3800000",
			v.PayerID, v.LiveMicros, js(v.Scopes))
	}
	w.advance(time.Hour)
	w.f.EndSponsorship(sp)
	w.report(t, w.item(start+60, start+60, 8_000_000, 25_000)) // 200 000, its window sponsored
	if v = w.accountEntry(t).Verdict; v.PayerID != w.a || v.LiveMicros != 9_800_000 || *v.Scopes.Account.LeftMicros != 3_600_000 {
		t.Errorf("ended: payer %s, live %d, scopes %s; want a, 9800000, account left 3600000", v.PayerID, v.LiveMicros, js(v.Scopes))
	}
	if v = w.verdicts(t, account.VerdictEntry{AccountID: w.sponsor})[0]; v.LiveMicros != 48_800_000 {
		t.Errorf("the sponsor's live balance: %d; want 48800000, the late item of a sponsored window its own", v.LiveMicros)
	}
	w.f.Sponsor(w.sponsor, w.a, 300_000)
	now := w.nowUnix()
	w.report(t, w.item(now, now, 12_000_000, 25_000)) // 300 000
	if v = w.accountEntry(t).Verdict; v.Reason != account.ReasonSponsorCap || *v.Scopes.Sponsorship.LeftMicros != 0 {
		t.Errorf("a cap of 300 000 spent: %s %q, scopes %s; want sponsor_cap, nothing left", v.Verdict, v.Reason, js(v.Scopes))
	}
}

// An outside reader's hot item names its account's own id as its principal
// and no key (private-reads-design.md §7.2): the fake, its usage handling
// unchanged, applies it and counts it in the payer's live balance (the
// sponsor's while a sponsorship covers the account, and its cap) and the
// account's budget, and toward no principal or key: an account's id is none
// of its principals.
func TestAccountFakeCountsAnOutsideItemAtTheAccountAlone(t *testing.T) {
	for _, sponsored := range []bool{false, true} {
		w := newWorld(t)
		w.f.SetBudget(LevelAccount, w.a, 1000, 0)
		w.f.SetBudget(LevelPrincipal, w.p, 100, 0)
		w.f.SetBudget(LevelKey, w.k, 100, 0)
		w.f.SetBalance(w.a, 10_000)
		var sp string
		if sponsored {
			sp = w.f.Sponsor(w.sponsor, w.a, 2000)
		}
		outside := w.itemByKey(500)
		outside.PrincipalID, outside.KeyID = w.a, ""
		if got := w.report(t, outside); kinds(got.Outcomes)[0] != account.OutcomeApplied {
			t.Fatalf("sponsored %v: the outside item: %q; want applied", sponsored, kinds(got.Outcomes))
		}
		left := func(s *account.Scope) int64 { return *s.LeftMicros }
		v := w.keyBundle(t).Verdict
		if left(v.Scopes.Account) != 500 || left(v.Scopes.Principal) != 100 || left(v.Scopes.Key) != 100 {
			t.Errorf("sponsored %v: scopes %s; want the account's 500 left, the principal's and key's 100 each", sponsored, js(v.Scopes))
		}
		payerLive := int64(9_500)
		if sponsored {
			payerLive = 49_999_500
			if left(v.Scopes.Sponsorship) != 1500 {
				t.Errorf("sponsorship %s: %s; want 1500 of its cap left", sp, js(v.Scopes.Sponsorship))
			}
		}
		if v.LiveMicros != payerLive {
			t.Errorf("sponsored %v: the payer's live balance %d; want %d", sponsored, v.LiveMicros, payerLive)
		}
		if got := w.verdicts(t, account.VerdictEntry{AccountID: w.a})[0]; sponsored && got.PayerID != w.sponsor {
			t.Errorf("sponsored: payer %s; want the sponsor", got.PayerID)
		}
	}
}

// POST /v1/usage:void answers a void as productapi.void at 49551b2f does:
// an outcome per event id, in order, each naming its id as sent: an item
// kept is voided, out of spend, its id staying consumed, so resent it
// answers duplicate; an id never kept is not_found; none is []. A field the
// body lacks is 400 invalid_json; a key without usage 403 missing_scope.
func TestFakeVoidRoute(t *testing.T) {
	w := newWorld(t) // a's balance 10 000 000
	it := w.items(1)[0]
	w.report(t, it)
	ids := []string{strings.Repeat("f", 64), strings.ToUpper(it.EventID)}
	got := w.void(t, ids...)
	if want := []string{account.OutcomeNotFound, account.OutcomeVoided}; !reflect.DeepEqual(kinds(got), want) ||
		got[0].EventID != ids[0] || got[1].EventID != ids[1] {
		t.Errorf("void [ffff…, the item's id in uppercase]: %+v; want %q, naming the ids as sent", got, want)
	}
	if live := w.keyBundle(t).Verdict.LiveMicros; live != 10_000_000 {
		t.Errorf("the item voided: live %d; want 10000000", live)
	}
	if got := w.report(t, it); kinds(got.Outcomes)[0] != account.OutcomeDuplicate {
		t.Errorf("the item reported again: %q; want duplicate", kinds(got.Outcomes))
	}
	if rec := raw(t, w.f, w.billingUsageOnly, http.MethodPost, "/v1/usage:void", `{"event_ids":[]}`); rec.Code != http.StatusOK ||
		strings.TrimSpace(rec.Body.String()) != `{"outcomes":[]}` {
		t.Errorf("no ids, by a key holding usage alone: %d %s; want 200 {\"outcomes\":[]}", rec.Code, rec.Body)
	}
	if rec := raw(t, w.f, w.billing, http.MethodPost, "/v1/usage:void", `{"event_ids":[],"extra":1}`); rec.Code != http.StatusBadRequest ||
		errCode(rec) != "invalid_json" {
		t.Errorf("a field the body lacks: %d %s; want 400 invalid_json", rec.Code, rec.Body)
	}
	if rec := raw(t, w.f, w.layout, http.MethodPost, "/v1/usage:void", voidBody(it.EventID)); rec.Code != http.StatusForbidden ||
		errCode(rec) != "missing_scope" {
		t.Errorf("the layout's key: %d %s; want 403 missing_scope", rec.Code, rec.Body)
	}
}

// A void takes items back, id by id, in order, as usage.Void at 49551b2f
// does: an item applied while its charge window is open is voided, its id
// staying consumed, so resent it answers duplicate; one applied before
// FreezeCharges closed its window is frozen, its charge corrected in Pay;
// an id never kept is not_found. More ids than max_items_per_report (1000)
// is 400 too_many_items, 1000 not.
func TestFakeVoid(t *testing.T) {
	w := newWorld(t) // a's balance 10 000 000
	list := w.items(3)
	a, b, c := list[0], list[1], list[2]
	w.report(t, a, b)
	w.f.FreezeCharges()
	w.report(t, c)
	got := w.void(t, c.EventID, a.EventID, strings.Repeat("f", 64))
	if want := []string{account.OutcomeVoided, account.OutcomeFrozen, account.OutcomeNotFound}; !reflect.DeepEqual(kinds(got), want) {
		t.Errorf("void [c, a, ffff…]: %q; want %q", kinds(got), want)
	}
	if live := w.keyBundle(t).Verdict.LiveMicros; live != 9_950_000 {
		t.Errorf("a, b and c of 25 000 each, c voided: live %d; want 9950000", live)
	}
	if got := w.report(t, c); kinds(got.Outcomes)[0] != account.OutcomeDuplicate {
		t.Errorf("c reported again: %q; want duplicate", kinds(got.Outcomes))
	}
	many := make([]string, 1001)
	for i := range many {
		many[i] = newEventID()
	}
	if all := w.void(t, many[:1000]...); len(all) != 1000 || all[999].Outcome != account.OutcomeNotFound {
		t.Errorf("1000 ids: %d outcomes; want 1000, each not_found", len(all))
	}
	if rec := raw(t, w.f, w.billing, http.MethodPost, "/v1/usage:void", voidBody(many...)); rec.Code != http.StatusBadRequest ||
		errCode(rec) != "too_many_items" {
		t.Errorf("1001 ids: %d %.200s; want 400 too_many_items", rec.Code, rec.Body)
	}
}

// A void takes an applied item out of spend (usage.void at 49551b2f): its
// payer's live balance, its scopes' budgets and its sponsorship's cap have
// it back, each that counted it: a balance or a budget set after it was
// applied does not; a frozen item stays. A held item is voided whenever,
// counted nowhere, and released no more; a voided one answers voided
// again, taken back once. An item released after a freeze is in the open
// charge window, so it is voided.
func TestFakeVoidTakesSpendBack(t *testing.T) {
	w := newWorld(t) // a's balance 10 000 000
	w.f.SetBudget(LevelKey, w.k, 1_000_000, 0)
	check := func(name string, live, keyLeft int64) {
		t.Helper()
		if v := w.keyBundle(t).Verdict; v.LiveMicros != live || *v.Scopes.Key.LeftMicros != keyLeft {
			t.Errorf("%s: live %d, key left %d; want %d, %d", name, v.LiveMicros, *v.Scopes.Key.LeftMicros, live, keyLeft)
		}
	}
	x, y, held := w.itemByKey(100_000), w.itemByKey(200_000), w.itemByKey(50_000)
	w.f.Hold(held.EventID)
	w.report(t, x, y, held)
	if got := w.void(t, x.EventID, strings.ToUpper(x.EventID)); !reflect.DeepEqual(kinds(got), []string{"voided", "voided"}) {
		t.Errorf("x voided twice in one void: %q; want voided, voided", kinds(got))
	}
	check("x voided", 9_800_000, 800_000)
	w.f.FreezeCharges()
	if got := w.void(t, held.EventID, y.EventID, x.EventID); !reflect.DeepEqual(kinds(got), []string{"voided", "frozen", "voided"}) {
		t.Errorf("frozen, void [held, y, x]: %q; want voided, frozen, voided", kinds(got))
	}
	check("frozen, the held item voided", 9_800_000, 800_000)
	if !panics(func() { w.f.Release(held.EventID) }) {
		t.Error("the held item voided, then released: taken")
	}
	late := w.itemByKey(30_000)
	w.f.Hold(late.EventID)
	w.report(t, late)
	w.f.FreezeCharges()
	w.f.Release(late.EventID)
	check("an item released after a freeze", 9_770_000, 770_000)
	if got := w.void(t, late.EventID); kinds(got)[0] != account.OutcomeVoided {
		t.Errorf("the item released after a freeze voided: %q; want voided", kinds(got))
	}
	check("the item released after a freeze voided", 9_800_000, 800_000)
	z := w.itemByKey(10_000)
	w.report(t, z)
	w.f.SetBalance(w.a, 5_000_000)
	w.f.SetBudget(LevelKey, w.k, 500_000, 0)
	w.void(t, z.EventID)
	check("an item voided after a balance and a budget set", 5_000_000, 500_000)
	w.f.Sponsor(w.sponsor, w.a, 1_000_000)
	now := w.nowUnix()
	s := w.item(now, now, 20_000_000, 25_000) // 500 000
	w.report(t, s)
	w.void(t, s.EventID)
	if v := w.accountEntry(t).Verdict; v.LiveMicros != 50_000_000 || *v.Scopes.Sponsorship.LeftMicros != 1_000_000 {
		t.Errorf("a sponsored item voided: live %d, scopes %s; want 50000000, sponsorship left 1000000", v.LiveMicros, js(v.Scopes))
	}
}
