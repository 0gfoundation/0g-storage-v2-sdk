package register

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// Bound is what BindEmail bound: the address, as the account service
// stores it, trimmed and lower-cased; the id of the user it is bound to; and
// whether the wallet's sign-in made that user, a wallet that never signed in
// before, say, passed by mistake: unbind it with UnbindEmail then.
type Bound struct {
	Address string
	User    string
	NewUser bool
}

// BindEmail binds address as an email login of the user wallet signs in as,
// whichever it is, and answers what it bound: it signs in with wallet as Key
// does, has the account service mail a code to address (POST
// /v1/me/logins/email/start), asks code for it and links the address with it
// (POST /v1/me/logins), on that session. An address the user holds already
// is bound again, no error. A service's refusal is an *account.Error, as
// auth.md names them: 401 bad_code for a wrong, used or expired code, 409
// login_taken for an address another user holds, 429 rate_limited or
// locked_out, 401 invalid_session for a session that ended while the code
// was typed. Each call is tried once, as byMailedCode says.
func BindEmail(ctx context.Context, cfg Config, wallet *ecdsa.PrivateKey, address string,
	code func(ctx context.Context) (string, error)) (Bound, error) {
	if code == nil {
		return Bound{}, errors.New("register: binding an email needs a way to ask for the mailed code")
	}
	s, a, stored, err := signInToLink(ctx, cfg, wallet, address)
	if err != nil {
		return Bound{}, err
	}
	if err := s.byMailedCode(ctx, "/v1/me/logins/email/start", "/v1/me/logins", address,
		map[string]string{"kind": "email"}, code, nil); err != nil {
		return Bound{}, err
	}
	return Bound{Address: stored, User: a.UserID, NewUser: a.Created}, nil
}

// signInToLink checks what BindEmail and UnbindEmail act on, signs in with
// wallet as Key does, and answers the service holding the session, the
// sign-in's answer and the address as the account service stores it
// (StoredAddress). Nothing is called for a nil wallet, a blank address or a
// config a wallet cannot sign in with.
func signInToLink(ctx context.Context, cfg Config, wallet *ecdsa.PrivateKey, address string) (
	s *service, a signInAnswer, stored string, err error) {
	stored = StoredAddress(address)
	switch {
	case wallet == nil:
		return nil, a, "", errors.New("register: an email login is linked or unlinked by a wallet's sign-in: there is none")
	case stored == "":
		return nil, a, "", errors.New("register: there is no address")
	}
	if err := checkWallet(cfg); err != nil {
		return nil, a, "", err
	}
	if err := checkService(cfg.AccountService); err != nil {
		return nil, a, "", err
	}
	s = &service{cfg: withDefaults(cfg)}
	if a, err = s.signIn(ctx, SignIn{Wallet: wallet}); err != nil {
		return nil, signInAnswer{}, "", err
	}
	return s, a, stored, nil
}

// StoredAddress is address as the account service stores an email login:
// trimmed and lower-cased.
func StoredAddress(address string) string { return strings.ToLower(strings.TrimSpace(address)) }

// UnbindEmail removes address, an email login, from the user wallet signs in
// as, and answers it as the account service stores it: it signs in as
// BindEmail does and calls DELETE /v1/me/logins/email/{address}, on that
// session, which ends every session of the user. It is how an address bound
// with the wrong wallet is moved: unbound with that wallet, then bound with
// the right one. A service's refusal is an *account.Error, as auth.md names
// them: 404 no_such_login for an address the user does not hold, 400
// bad_login for one that is no email, 409 last_login when it is the user's
// last login that signs in, 401 invalid_session for a session that ended.
// The call is tried once: one whose answer was lost has ended the session
// it would be repeated on.
func UnbindEmail(ctx context.Context, cfg Config, wallet *ecdsa.PrivateKey, address string) (removed string, err error) {
	s, _, stored, err := signInToLink(ctx, cfg, wallet, address)
	if err != nil {
		return "", err
	}
	if err := s.callOnce(ctx, http.MethodDelete, "/v1/me/logins/email/"+url.PathEscape(stored), nil, nil); err != nil {
		return "", err
	}
	return stored, nil
}
