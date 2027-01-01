package register

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// signInAnswer is what a sign-in answers, the fields Key and BindEmail
// read of it: the session, the user's id, whether this sign-in made the
// user, and whether the user holds an email login.
type signInAnswer struct {
	Session    string `json:"session"`
	UserID     string `json:"user_id"`
	Created    bool   `json:"created"`
	EmailBound bool   `json:"email_bound"`
}

// checkConsole refuses a console URL that is not scheme://host[:port], a
// path allowed: a wallet sign-in names its host as the domain and the URL
// as the URI.
func checkConsole(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Opaque != "" || u.User != nil {
		return errors.New("register: the console's URL is not scheme://host[:port]")
	}
	return nil
}

// signIn signs in as in says, by an emailed code or by a wallet, holds the
// session, in memory only, as the token of the calls after it, and answers
// the sign-in.
func (s *service) signIn(ctx context.Context, in SignIn) (signInAnswer, error) {
	var a signInAnswer
	var err error
	if in.Wallet != nil {
		a, err = s.signInByWallet(ctx, in)
	} else {
		a, err = s.signInByEmail(ctx, in)
	}
	if err != nil {
		return signInAnswer{}, err
	}
	if a.Session == "" {
		return signInAnswer{}, fmt.Errorf("%w: the sign-in answers no session", ErrMalformedAnswer)
	}
	s.token = a.Session
	return a, nil
}

// signInByEmail has the service mail a code to in.Email, asks in.Code for
// it and signs in with it.
func (s *service) signInByEmail(ctx context.Context, in SignIn) (signInAnswer, error) {
	var a signInAnswer
	err := s.byMailedCode(ctx, "/v1/auth/email/start", "/v1/auth/email/verify", in.Email, nil, in.Code, &a)
	return a, err
}

// byMailedCode has the service mail a code to address (POST start
// {"address"}), asks code for it only once that call succeeds, and posts
// {"address","code"} with the fields of extra to finish, its answer
// decoding into out as callOnce says. Each call is tried once: a second
// start mails a code that replaces the first, and a finish whose answer was
// lost has used its code.
func (s *service) byMailedCode(ctx context.Context, start, finish, address string, extra map[string]string,
	code func(ctx context.Context) (string, error), out any) error {
	body, err := json.Marshal(map[string]string{"address": address})
	if err != nil {
		return fmt.Errorf("register: encode the address: %w", err)
	}
	if err := s.callOnce(ctx, http.MethodPost, start, body, nil); err != nil {
		return err
	}
	typed, err := code(ctx)
	if err != nil {
		return fmt.Errorf("register: the mailed code: %w", err)
	}
	fields := map[string]string{"address": address, "code": typed}
	maps.Copy(fields, extra)
	if body, err = json.Marshal(fields); err != nil {
		return fmt.Errorf("register: encode the code: %w", err)
	}
	return s.callOnce(ctx, http.MethodPost, finish, body, out)
}

// signInByWallet asks for a nonce, has in.Wallet sign the EIP-4361 message
// over it, for the console's host and URL, cfg.ChainID and cfg.Now(), and
// signs in with it.
func (s *service) signInByWallet(ctx context.Context, in SignIn) (signInAnswer, error) {
	var n keyNonce
	if err := s.callOnce(ctx, http.MethodPost, "/v1/auth/wallet/nonce", nil, &n); err != nil {
		return signInAnswer{}, err
	}
	if !nonceForm.MatchString(n.Nonce) {
		return signInAnswer{}, fmt.Errorf("%w: the sign-in nonce is not 32 lowercase hex", ErrMalformedAnswer)
	}
	console, _ := url.Parse(s.cfg.Console) // checked by checkConsole
	msg := account.SignInMessage(console.Host, crypto.PubkeyToAddress(in.Wallet.PublicKey), s.cfg.Console,
		s.cfg.ChainID, n.Nonce, s.cfg.Now())
	sig, err := account.Sign(in.Wallet, msg)
	if err != nil {
		return signInAnswer{}, err
	}
	body, err := json.Marshal(map[string]string{"message": msg, "signature": sig})
	if err != nil {
		return signInAnswer{}, fmt.Errorf("register: encode the signed message: %w", err)
	}
	var a signInAnswer
	return a, s.callOnce(ctx, http.MethodPost, "/v1/auth/wallet/verify", body, &a)
}

// accountRow is a row of GET /v1/accounts, the fields pick reads of it.
type accountRow struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Role        string `json:"role"`
	PrincipalID string `json:"principal_id"`
}

// pick is the account the signed-in user registers in, cfg.Account when
// set, else its personal account, with the principal the key acts as:
// cfg.Principal when set, else its own there. An account the user is not in
// is ErrNoSuchAccount, one it manages billing of ErrBillingRole; each names
// the user's accounts, and neither asks for a nonce.
func (s *service) pick(ctx context.Context) (accountRow, error) {
	var list struct {
		Accounts []accountRow `json:"accounts"`
	}
	if err := s.call(ctx, http.MethodGet, "/v1/accounts", nil, "", &list); err != nil {
		return accountRow{}, err
	}
	i := slices.IndexFunc(list.Accounts, func(a accountRow) bool {
		if s.cfg.Account != "" {
			return a.ID == s.cfg.Account
		}
		return a.Kind == "personal"
	})
	if i < 0 {
		return accountRow{}, fmt.Errorf("%w; yours: %s", ErrNoSuchAccount, accountsOf(list.Accounts))
	}
	a := list.Accounts[i]
	switch {
	case a.Role == "billing":
		return accountRow{}, fmt.Errorf("%w; yours: %s", ErrBillingRole, accountsOf(list.Accounts))
	case s.cfg.Principal != "":
		a.PrincipalID = s.cfg.Principal
	case a.PrincipalID == "":
		return accountRow{}, fmt.Errorf("%w: the account names no principal of yours", ErrMalformedAnswer)
	}
	return a, nil
}

// accountsOf is rows as "<id> (<kind>, <role>)", comma-separated; "none"
// when there are none.
func accountsOf(rows []accountRow) string {
	if len(rows) == 0 {
		return "none"
	}
	out := make([]string, len(rows))
	for i, a := range rows {
		out[i] = a.ID + " (" + a.Kind + ", " + a.Role + ")"
	}
	return strings.Join(out, ", ")
}
