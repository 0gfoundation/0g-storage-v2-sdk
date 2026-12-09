package accountfake

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// userRow is a user as the fake keeps it: its personal account and its
// member principal there, the owner, made with it; and whether it holds an
// email login. A user holds the login it was made by, and the email logins
// it links (link.go).
type userRow struct {
	account, principal string
	email              bool
}

// login is a way to sign in: an email address, in lower case, or a wallet's
// address, "0x" and 40 hex digits in lower case.
type login struct {
	email   bool
	subject string
}

// sessionRow is a session: its user, and when it expires, in unix seconds;
// it is good until, not at, then.
type sessionRow struct {
	user      string
	expiresAt int64
}

// codeRow is a code mailed to an address, and when it expires, in unix
// seconds; it is good until, not at, then.
type codeRow struct {
	code      string
	expiresAt int64
}

// errBadLogin is a login that is not well formed (identity.ErrBadLogin at
// 49551b2f): 400 bad_login.
var errBadLogin = errors.New("that is not a well-formed login")

var walletSubject = regexp.MustCompile(`^0x[0-9a-f]{40}$`)

// emailLogin is the email login of address, trimmed and in lower case, as
// identity.Normalize has it: one "@" between a local part and a domain.
func emailLogin(address string) (login, error) {
	s := strings.ToLower(strings.TrimSpace(address))
	local, domain, ok := strings.Cut(s, "@")
	if !ok || local == "" || domain == "" || strings.Contains(domain, "@") {
		return login{}, fmt.Errorf("%w: email %q", errBadLogin, address)
	}
	return login{email: true, subject: s}, nil
}

// walletLogin is the wallet login of address, in any case.
func walletLogin(address string) (login, error) {
	s := strings.ToLower(strings.TrimSpace(address))
	if !walletSubject.MatchString(s) {
		return login{}, fmt.Errorf("%w: wallet %q", errBadLogin, address)
	}
	return login{subject: s}, nil
}

// User is the user holding login, an email address or a wallet's 0x
// address, its personal account and its member principal there, the owner.
// When no user holds login, it is made, with that account and principal;
// the account is email_bound when login is an email. A login that is
// neither panics: a test's mistake.
func (f *Fake) User(login string) (user, account, principal string) {
	l, err := walletLogin(login)
	if strings.Contains(login, "@") {
		l, err = emailLogin(login)
	}
	if err != nil {
		panic("accountfake: " + err.Error())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	user, _ = f.userOf(l)
	u := f.users[user]
	return user, u.account, u.principal
}

// userOf is the id of the user holding l, made as User makes it when none
// does, and whether it was made. The caller holds the mutex.
func (f *Fake) userOf(l login) (id string, created bool) {
	if id, ok := f.logins[l]; ok {
		return id, false
	}
	id, acct, principal := newID(), newID(), newID()
	f.accounts[acct] = accountRow{kind: "personal", status: "active", emailBound: l.email}
	f.principals[principal] = principalRow{account: acct, kind: "member", userID: id, role: "owner", status: "active"}
	f.users[id] = userRow{account: acct, principal: principal, email: l.email}
	f.joined[id] = []string{principal}
	f.logins[l] = id
	return id, true
}

// issueSession is a new session of user, good for SessionTTLSecs, and its
// token: 32 random bytes in base64url. The caller holds the mutex.
func (f *Fake) issueSession(user string) (token string, s sessionRow) {
	var b [32]byte
	rand.Read(b[:]) // never fails: crypto/rand ends the program instead
	token = base64.RawURLEncoding.EncodeToString(b[:])
	s = sessionRow{user: user, expiresAt: f.now().Unix() + f.cfg.SessionTTLSecs}
	f.sessions[token] = s
	return token, s
}

// signIn answers a sign-in by l as authapi's signIn does: a new session for
// the user holding l, made as User makes it when none does (created), and
// whether that user holds an email login.
func (f *Fake) signIn(w http.ResponseWriter, l login) {
	f.mu.Lock()
	user, created := f.userOf(l)
	token, s := f.issueSession(user)
	email := f.users[user].email
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, struct {
		Session    string `json:"session"`
		ExpiresAt  int64  `json:"expires_at"`
		UserID     string `json:"user_id"`
		Created    bool   `json:"created"`
		EmailBound bool   `json:"email_bound"`
	}{token, s.expiresAt, user, created, email})
}

// EmailCode is the code last mailed to address, while it is unused and
// unexpired.
func (f *Fake) EmailCode(address string) (code string, ok bool) {
	l, err := emailLogin(address)
	if err != nil {
		return "", false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.codes[l.subject]
	if !ok || f.now().Unix() >= c.expiresAt {
		return "", false
	}
	return c.code, true
}

// serveEmailStart answers POST /v1/auth/email/start {"address"} as
// authapi.emailStart does: a code of six random digits mailed to the
// address, good for CodeTTLSecs, replacing any pending; 202 and no body. An
// address that is no email is 400 bad_login. The fake keeps no rate limits
// or lockouts.
func (f *Fake) serveEmailStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Address string `json:"address"`
	}
	if !decode(w, r, &req) {
		return
	}
	l, err := emailLogin(req.Address)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_login", errBadLogin.Error())
		return
	}
	f.mailCode(l)
	w.WriteHeader(http.StatusAccepted)
}

// mailCode mails l a code of six random digits, good for CodeTTLSecs,
// replacing any pending.
func (f *Fake) mailCode(l login) {
	n, _ := rand.Int(rand.Reader, big.NewInt(1_000_000)) // never fails: crypto/rand ends the program instead
	f.mu.Lock()
	f.codes[l.subject] = codeRow{code: fmt.Sprintf("%06d", n.Int64()), expiresAt: f.now().Unix() + f.cfg.CodeTTLSecs}
	f.mu.Unlock()
}

// useCode uses up l's pending code when it is code and unexpired, and
// reports whether it was; a wrong code leaves the pending one.
func (f *Fake) useCode(l login, code string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.codes[l.subject]
	ok = ok && f.now().Unix() < c.expiresAt && subtle.ConstantTimeCompare([]byte(c.code), []byte(code)) == 1
	if ok {
		delete(f.codes, l.subject)
	}
	return ok
}

// serveEmailVerify answers POST /v1/auth/email/verify {"address","code"} as
// authapi.emailVerify does: the pending code of the address signs in once
// (signIn), used up; a wrong code is 401 bad_code and leaves the pending
// one, and no code pending, or one expired, is 401 bad_code too. An address
// that is no email is 400 bad_login.
func (f *Fake) serveEmailVerify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Address string `json:"address"`
		Code    string `json:"code"`
	}
	if !decode(w, r, &req) {
		return
	}
	l, err := emailLogin(req.Address)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_login", errBadLogin.Error())
		return
	}
	if !f.useCode(l, req.Code) {
		writeError(w, http.StatusUnauthorized, "bad_code", "the code is wrong or has expired")
		return
	}
	f.signIn(w, l)
}

// serveWalletNonce answers POST /v1/auth/wallet/nonce as authapi.walletNonce
// does: {"nonce"}, 16 random bytes in lowercase hex, single use, good for
// NonceTTLSecs. It reads no body.
func (f *Fake) serveWalletNonce(w http.ResponseWriter, r *http.Request) {
	var b [16]byte
	rand.Read(b[:]) // never fails: crypto/rand ends the program instead
	nonce := hex.EncodeToString(b[:])
	f.mu.Lock()
	f.nonces[nonce] = f.now().Unix() + f.cfg.NonceTTLSecs
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"nonce": nonce})
}

// serveWalletVerify answers POST /v1/auth/wallet/verify
// {"message","signature"} as authapi.walletVerify does: the wallet the
// message proves (prove) signs in (signIn). A message not in EIP-4361's
// exact form is 400 malformed_message; one that does not sign in, 401
// signin_refused.
func (f *Fake) serveWalletVerify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Message   string `json:"message"`
		Signature string `json:"signature"`
	}
	if !decode(w, r, &req) {
		return
	}
	l, err := f.prove(req.Message, req.Signature)
	switch {
	case errors.Is(err, errMalformed):
		writeError(w, http.StatusBadRequest, "malformed_message", "that is not a well-formed sign-in message")
	case err != nil:
		writeError(w, http.StatusUnauthorized, "signin_refused", "the signed message does not sign in")
	default:
		f.signIn(w, l)
	}
}

// errRefused is a well-formed message that does not sign in
// (wallet.ErrRefused at 49551b2f).
var errRefused = errors.New("sign-in refused")

// prove is the wallet login msg proves, as wallet.Flow.Prove at 49551b2f
// has it, line for line: the message must name SignInDomain, be current
// within SignInSkewSecs, be signed (EIP-191) by the address it names, and
// carry a nonce serveWalletNonce issued, unexpired, which this uses up. The
// signer is checked first, so a forged message cannot spend someone's
// nonce.
func (f *Fake) prove(msg, sig string) (login, error) {
	m, err := parseMessage(msg)
	if err != nil {
		return login{}, err
	}
	refuse := func(why string) (login, error) {
		return login{}, fmt.Errorf("%w: %s", errRefused, why)
	}
	if m.domain != f.cfg.SignInDomain {
		return refuse("the message names another domain")
	}
	now := f.now()
	skew := time.Duration(f.cfg.SignInSkewSecs) * time.Second
	switch {
	case m.issuedAt.After(now.Add(skew)):
		return refuse("the message is issued in the future")
	case !m.notBefore.IsZero() && m.notBefore.After(now.Add(skew)):
		return refuse("the message is not valid yet")
	case !m.expires.IsZero() && !now.Add(-skew).Before(m.expires):
		return refuse("the message has expired")
	}
	signer, err := account.Signer(msg, sig)
	if err != nil {
		return refuse(err.Error())
	}
	addr := strings.ToLower(signer.Hex())
	if addr != strings.ToLower(m.address) {
		return refuse("the message is signed by another address")
	}
	f.mu.Lock()
	expires, ok := f.nonces[m.nonce]
	delete(f.nonces, m.nonce)
	f.mu.Unlock()
	if !ok || expires <= now.Unix() {
		return refuse("the nonce is unknown, used or expired")
	}
	return login{subject: addr}, nil
}

// errMalformed is a message that is not EIP-4361's exact form
// (wallet.ErrMalformed at 49551b2f).
var errMalformed = errors.New("malformed sign-in message")

// message is the part of a Sign-In with Ethereum message (EIP-4361) that
// prove reads; the rest is only checked for its form. Times absent from the
// message are zero.
type message struct {
	domain, address, nonce       string
	issuedAt, expires, notBefore time.Time
}

const header = " wants you to sign in with your Ethereum account:"

var (
	nonceForm   = regexp.MustCompile(`^[A-Za-z0-9]{8,64}$`)
	chainIDForm = regexp.MustCompile(`^[1-9][0-9]{0,15}$`)
)

// parseMessage reads s strictly, as wallet's parseMessage at 49551b2f does,
// line for line: the lines in EIP-4361's order, nothing missing, nothing
// extra, no trailing newline, the address EIP-55 checksummed.
func parseMessage(s string) (message, error) {
	lines := strings.Split(s, "\n")
	bad := func(why string) (message, error) { return message{}, fmt.Errorf("%w: %s", errMalformed, why) }
	var m message
	origin, ok := strings.CutSuffix(lines[0], header)
	if !ok || origin == "" || len(lines) < 9 {
		return bad("no header")
	}
	m.domain = origin
	if _, d, ok := strings.Cut(origin, "://"); ok { // an optional scheme
		m.domain = d
	}
	m.address = lines[1]
	if !common.IsHexAddress(m.address) || common.HexToAddress(m.address).Hex() != m.address {
		return bad("the address is not EIP-55 checksummed")
	}
	i := 4 // after the address, a blank line, then the statement line, empty or not
	if lines[2] != "" {
		return bad("no blank line after the address")
	}
	if lines[3] != "" {
		if lines[4] != "" {
			return bad("no blank line after the statement")
		}
		i = 5
	}
	field := func(prefix string) (string, bool) {
		if i < len(lines) && strings.HasPrefix(lines[i], prefix) {
			i++
			return lines[i-1][len(prefix):], true
		}
		return "", false
	}
	var err error
	uri, ok := field("URI: ")
	if u, perr := url.Parse(uri); !ok || perr != nil || u.Scheme == "" {
		return bad("URI")
	}
	if v, ok := field("Version: "); !ok || v != "1" {
		return bad("version")
	}
	if v, ok := field("Chain ID: "); !ok || !chainIDForm.MatchString(v) {
		return bad("chain ID")
	}
	if m.nonce, ok = field("Nonce: "); !ok || !nonceForm.MatchString(m.nonce) {
		return bad("nonce")
	}
	for _, t := range []struct {
		prefix   string
		at       *time.Time
		required bool
	}{{"Issued At: ", &m.issuedAt, true}, {"Expiration Time: ", &m.expires, false}, {"Not Before: ", &m.notBefore, false}} {
		v, ok := field(t.prefix)
		if !ok && !t.required {
			continue
		}
		if *t.at, err = time.Parse(time.RFC3339, v); !ok || err != nil {
			return bad(strings.TrimSuffix(t.prefix, ": "))
		}
	}
	field("Request ID: ") // optional
	if _, ok := field("Resources:"); ok {
		for i < len(lines) {
			if _, ok := field("- "); !ok {
				return bad("a resource")
			}
		}
	}
	if i != len(lines) {
		return bad(fmt.Sprintf("unexpected line %d", i+1))
	}
	return m, nil
}
