// Package register registers a storage key with the 0G account service
// (storage-accounts-design.md §15): it signs in, asks the service for a
// nonce, has the key sign the registration message over it and registers
// the key's address as a storage product key of an account and principal.
// The key itself never leaves the process. BindEmail binds an email address
// to the user a wallet signs in as, by the code mailed to it, and
// UnbindEmail removes one from it.
package register

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/hostport"
)

// The defaults a zero Config field takes, and the most of a 2xx answer read.
const (
	DefaultName     = "0g-storage-client"
	DefaultAttempts = 3
	DefaultBackoff  = 500 * time.Millisecond
	DefaultTimeout  = 30 * time.Second

	maxAnswerBytes = 64 << 10
)

// Config says where to register and what.
type Config struct {
	AccountService string           // the account service's base URL: https://host[:port], or http:// on a loopback host; no path
	Console        string           // the console's URL: a wallet sign-in names its host[:port] as the domain and the URL as the URI
	ChainID        uint64           // the Chain ID line of a wallet sign-in
	Account        string           // the account to register in; "": the signed-in user's personal account
	Principal      string           // the principal the key acts as; "": the signed-in user's own in Account
	Name           string           // the key's name in the console; "": DefaultName
	HTTP           *http.Client     // nil: one with DefaultTimeout
	Attempts       int              // 0: DefaultAttempts
	Backoff        time.Duration    // 0: DefaultBackoff
	Now            func() time.Time // a wallet sign-in's Issued At; nil: time.Now
}

// SignIn is how Key gets its credential: exactly one of an email (with
// Code), a wallet, or a management key.
type SignIn struct {
	Email   string                                    // an email sign-in, with Code
	Code    func(ctx context.Context) (string, error) // asked for the mailed code once the service has sent it
	Wallet  *ecdsa.PrivateKey                         // a wallet sign-in
	MgmtKey string                                    // no sign-in: a console management key, "mk-…", holding keys:create
}

// Registered is the key the service registered. Address is in EIP-55.
// NoEmail says that the account is the signed-in user's own and that user
// holds no email login, so nobody is warned before its unpaid data is
// erased; it is false of an org or by a management key, where Key cannot
// tell.
type Registered struct {
	KeyID, Address, AccountID, PrincipalID string
	NoEmail                                bool
}

var (
	ErrUnknownOutcome  = errors.New("register: the key may or may not be registered")
	ErrNeedAccount     = errors.New("register: name the account and the principal")
	ErrNoSuchAccount   = errors.New("register: the signed-in user is in no such account")
	ErrBillingRole     = errors.New("register: a billing manager holds no storage keys")
	ErrMalformedAnswer = errors.New("register: the account service's answer is malformed")
)

// Key signs in as in says, registers key as a storage product key of the
// account and principal cfg names and answers what the service registered.
// A service's refusal is an *account.Error.
func Key(ctx context.Context, cfg Config, in SignIn, key *ecdsa.PrivateKey) (Registered, error) {
	if err := check(cfg, in, key); err != nil {
		return Registered{}, err
	}
	cfg = withDefaults(cfg)
	s := &service{cfg: cfg}
	if in.MgmtKey != "" {
		if cfg.Account == "" || cfg.Principal == "" {
			return Registered{}, fmt.Errorf("%w: a management key cannot learn its account or principal: pass both, as the console shows them", ErrNeedAccount)
		}
		s.token = in.MgmtKey
		return s.register(ctx, cfg.Account, cfg.Principal, key)
	}
	a, err := s.signIn(ctx, in)
	if err != nil {
		return Registered{}, err
	}
	to, err := s.pick(ctx)
	if err != nil {
		return Registered{}, err
	}
	got, err := s.register(ctx, to.ID, to.PrincipalID, key)
	if err != nil {
		return Registered{}, err
	}
	got.NoEmail = to.Kind == "personal" && !a.EmailBound
	return got, nil
}

// mgmtKeyForm is a management key's token: mk- and 32 bytes in base64url.
var mgmtKeyForm = regexp.MustCompile(`^mk-[A-Za-z0-9_-]{43}$`)

// IsMgmtKey reports whether token has a console management key's form: mk-
// and 43 base64url characters.
func IsMgmtKey(token string) bool { return mgmtKeyForm.MatchString(token) }

// check refuses what Key cannot act on, saying what is wrong without
// echoing a value: a token or a key may be among them.
func check(cfg Config, in SignIn, key *ecdsa.PrivateKey) error {
	forms := 0
	for _, set := range []bool{in.Email != "", in.Wallet != nil, in.MgmtKey != ""} {
		if set {
			forms++
		}
	}
	switch {
	case forms != 1:
		return errors.New("register: sign in by exactly one of an email, a wallet or a management key")
	case in.MgmtKey != "" && !IsMgmtKey(in.MgmtKey):
		return errors.New("register: the management key is not mk- and 43 base64url characters")
	case in.Email != "" && in.Code == nil:
		return errors.New("register: an email sign-in needs a way to ask for the mailed code")
	case key == nil:
		return errors.New("register: there is no key to register")
	}
	if in.Wallet != nil {
		if err := checkWallet(cfg); err != nil {
			return err
		}
	}
	return checkService(cfg.AccountService)
}

// checkWallet refuses a config a wallet cannot sign in with: no console URL,
// one that is not scheme://host[:port], or no chain ID.
func checkWallet(cfg Config) error {
	switch {
	case cfg.Console == "":
		return errors.New("register: a wallet sign-in needs the console's URL")
	case cfg.ChainID == 0:
		return errors.New("register: a wallet sign-in needs the chain ID")
	}
	return checkConsole(cfg.Console)
}

// checkService refuses an account service URL that is not https://host[:port]
// (http:// on a loopback host), a trailing / allowed.
func checkService(s string) error {
	u, err := url.Parse(s)
	switch {
	case err != nil || u.Host == "" || u.Opaque != "" || u.User != nil:
		return errors.New("register: the account service's URL is not scheme://host[:port]")
	case u.Scheme != "https" && (u.Scheme != "http" || !hostport.Loopback(u.Hostname())):
		return errors.New("register: the account service's URL must be https, or http on this machine")
	case (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return errors.New("register: the account service's URL takes no path, query or fragment")
	}
	return nil
}

// withDefaults is cfg with each zero field its default.
func withDefaults(cfg Config) Config {
	cfg.AccountService = strings.TrimSuffix(cfg.AccountService, "/")
	if cfg.Name == "" {
		cfg.Name = DefaultName
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: DefaultTimeout}
	}
	if cfg.Attempts == 0 {
		cfg.Attempts = DefaultAttempts
	}
	if cfg.Backoff == 0 {
		cfg.Backoff = DefaultBackoff
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return cfg
}

// service is the account service, called with a bearer token once there is
// one.
type service struct {
	cfg   Config
	token string
}

// keyNonce is the answer to POST /v1/keys/nonce.
type keyNonce struct {
	Nonce string `json:"nonce"`
}

// nonceForm is the service's key nonce: 16 bytes in lowercase hex.
var nonceForm = regexp.MustCompile(`^[0-9a-f]{32}$`)

// keyRequest is the body of POST /v1/accounts/{id}/keys for a signed storage key.
type keyRequest struct {
	Type        string   `json:"type"`
	PrincipalID string   `json:"principal_id"`
	Purpose     string   `json:"purpose"`
	Name        string   `json:"name"`
	Products    []string `json:"products"`
	ExpiresAt   int64    `json:"expires_at"`
	Address     string   `json:"address"`
	Nonce       string   `json:"nonce"`
	Signature   string   `json:"signature"`
}

// keyAnswer is what the service answers a registration with, the fields
// Key reads of it.
type keyAnswer struct {
	ID          string   `json:"id"`
	Address     string   `json:"address"`
	AccountID   string   `json:"account_id"`
	PrincipalID string   `json:"principal_id"`
	Products    []string `json:"products"`
}

// register asks for a nonce, has key sign the registration message over it
// and registers key's address in acct as principal's storage key, every
// attempt under one fresh Idempotency-Key. A creation that may have
// registered the key without Key knowing is ErrUnknownOutcome, as unknown says.
func (s *service) register(ctx context.Context, acct, principal string, key *ecdsa.PrivateKey) (Registered, error) {
	var n keyNonce
	if err := s.call(ctx, http.MethodPost, "/v1/keys/nonce", nil, "", &n); err != nil {
		return Registered{}, err
	}
	if !nonceForm.MatchString(n.Nonce) {
		return Registered{}, fmt.Errorf("%w: the nonce is not 32 lowercase hex", ErrMalformedAnswer)
	}
	sig, err := account.Sign(key, account.RegistrationMessage(acct, principal, n.Nonce))
	if err != nil {
		return Registered{}, err
	}
	addr := crypto.PubkeyToAddress(key.PublicKey).Hex()
	body, err := json.Marshal(keyRequest{Type: "signed", PrincipalID: principal, Purpose: "product", Name: s.cfg.Name,
		Products: []string{"storage"}, Address: addr, Nonce: n.Nonce, Signature: sig})
	if err != nil {
		return Registered{}, fmt.Errorf("register: encode the key: %w", err)
	}
	var k keyAnswer
	path := "/v1/accounts/" + url.PathEscape(acct) + "/keys"
	resp, unsure, err := attempt(ctx, s.cfg, s.request(ctx, http.MethodPost, path, body, idempotencyKey()))
	if err := decode(http.MethodPost, path, resp, err, &k); err != nil {
		return Registered{}, unknown(err, unsure)
	}
	if err := k.check(addr, acct, principal); err != nil {
		return Registered{}, err
	}
	return Registered{KeyID: k.ID, Address: addr, AccountID: acct, PrincipalID: principal}, nil
}

// check holds the answer to what was asked: an id, the key's address in
// any case, the account, the principal and the storage product alone.
func (k keyAnswer) check(addr, acct, principal string) error {
	switch {
	case k.ID == "":
		return fmt.Errorf("%w: the key has no id", ErrMalformedAnswer)
	case !strings.EqualFold(k.Address, addr):
		return fmt.Errorf("%w: it names another address", ErrMalformedAnswer)
	case k.AccountID != acct:
		return fmt.Errorf("%w: it names another account", ErrMalformedAnswer)
	case k.PrincipalID != principal:
		return fmt.Errorf("%w: it names another principal", ErrMalformedAnswer)
	case !slices.Equal(k.Products, []string{"storage"}):
		return fmt.Errorf("%w: the key is not a storage key", ErrMalformedAnswer)
	}
	return nil
}

// idempotencyKey is 16 random bytes in lowercase hex.
func idempotencyKey() string {
	var b [16]byte
	rand.Read(b[:]) // never fails: crypto/rand ends the program instead
	return hex.EncodeToString(b[:])
}

// call sends method path with body (none when nil), the bearer token when
// there is one, and an Idempotency-Key when idem is not "", tried as
// attempt says. A 2xx answer decodes into out, or is not read when out is
// nil; one past maxAnswerBytes or not out's JSON is ErrMalformedAnswer.
// Any other answer is an *account.Error.
func (s *service) call(ctx context.Context, method, path string, body []byte, idem string, out any) error {
	resp, _, err := attempt(ctx, s.cfg, s.request(ctx, method, path, body, idem))
	return decode(method, path, resp, err, out)
}

// callOnce is call without an Idempotency-Key, tried once: a sign-in,
// which nothing makes safe to repeat.
func (s *service) callOnce(ctx context.Context, method, path string, body []byte, out any) error {
	cfg := s.cfg
	cfg.Attempts = 1
	resp, _, err := attempt(ctx, cfg, s.request(ctx, method, path, body, ""))
	return decode(method, path, resp, err, out)
}

// request makes, each time it is called, a request for method path with
// body, the bearer token and idem as call says.
func (s *service) request(ctx context.Context, method, path string, body []byte, idem string) func() (*http.Request, error) {
	return func() (*http.Request, error) {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, s.cfg.AccountService+path, rd)
		if err != nil {
			return nil, err
		}
		if s.token != "" {
			req.Header.Set("Authorization", "Bearer "+s.token)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if idem != "" {
			req.Header.Set("Idempotency-Key", idem)
		}
		return req, nil
	}
}

// decode reads what attempt answered as call says: err as it is, a 2xx
// answer into out, any other an *account.Error.
func decode(method, path string, resp *http.Response, err error, out any) error {
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return account.ReadError(resp)
	}
	if out == nil {
		return nil
	}
	raw, _ := io.ReadAll(resp.Body) // in memory: attempt read it
	if len(raw) > maxAnswerBytes || json.Unmarshal(raw, out) != nil {
		return fmt.Errorf("%w: %s %s is not answered with its JSON", ErrMalformedAnswer, method, path)
	}
	return nil
}
