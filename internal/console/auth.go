// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	// SessionLifetime is how long a sign-in lasts.
	SessionLifetime = 12 * time.Hour
	// MaxFailedSignIns is how many failed sign-ins one address gets in
	// FailedSignInWindow.
	MaxFailedSignIns = 5
	// FailedSignInWindow is the time MaxFailedSignIns counts over.
	FailedSignInWindow = time.Minute

	_sessionCookie = "wattplane_session"
	// The cookie a browser without a session gets with the sign-in form,
	// so that the form's token is tied to that browser.
	_visitorCookie   = "wattplane_visitor"
	_visitorLifetime = time.Hour
	_tokenField      = "token"
)

// session is one sign-in. Its cookie holds id and expires, signed.
type session struct {
	id      string
	expires time.Time
}

// auth holds the one account, signs the cookies and counts failed
// sign-ins.
type auth struct {
	email        string
	passwordHash []byte
	key          []byte
	now          func() time.Time

	mu sync.Mutex
	// ended holds the sessions that signed out, with their expiry: a
	// signed cookie is otherwise good until it expires.
	ended map[string]time.Time
	// failed holds the times of each address's failed sign-ins inside the
	// window.
	failed map[string][]time.Time
}

func newAuth(email string, passwordHash, key []byte, now func() time.Time) *auth {
	return &auth{
		email: email, passwordHash: passwordHash, key: key, now: now,
		ended: map[string]time.Time{}, failed: map[string][]time.Time{},
	}
}

// sign returns the signature of value for one use of the key.
func (a *auth) sign(use, value string) string {
	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte(use))
	mac.Write([]byte{0})
	mac.Write([]byte(value))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *auth) valid(use, value, signature string) bool {
	return hmac.Equal([]byte(a.sign(use, value)), []byte(signature))
}

func randomID() string {
	b := make([]byte, 18)
	// crypto/rand.Read never fails on the platforms Go supports.
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// signed returns "id.expiry.signature", the value of a cookie.
func (a *auth) signed(use, id string, expires time.Time) string {
	body := id + "." + strconv.FormatInt(expires.Unix(), 10)
	return body + "." + a.sign(use, body)
}

// read returns the id and expiry of a cookie value made by signed, if its
// signature holds and it has not expired.
func (a *auth) read(use, value string) (string, time.Time, bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 3 || parts[0] == "" || !a.valid(use, parts[0]+"."+parts[1], parts[2]) {
		return "", time.Time{}, false
	}
	unix, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return "", time.Time{}, false
	}
	expires := time.Unix(unix, 0)
	if !a.now().Before(expires) {
		return "", time.Time{}, false
	}
	return parts[0], expires, true
}

// session returns the request's session, if it carries a good one that has
// not signed out.
func (a *auth) session(r *http.Request) (session, bool) {
	c, err := r.Cookie(_sessionCookie)
	if err != nil {
		return session{}, false
	}
	id, expires, ok := a.read("session", c.Value)
	if !ok {
		return session{}, false
	}
	a.mu.Lock()
	_, ended := a.ended[id]
	a.mu.Unlock()
	if ended {
		return session{}, false
	}
	return session{id: id, expires: expires}, true
}

// start signs a browser in: it sets the session cookie.
func (a *auth) start(w http.ResponseWriter, r *http.Request) {
	expires := a.now().Add(SessionLifetime)
	a.setCookie(w, r, _sessionCookie, a.signed("session", randomID(), expires), expires)
	a.clearCookie(w, r, _visitorCookie)
}

// end signs a session out: its cookie is no longer good, and is removed.
func (a *auth) end(w http.ResponseWriter, r *http.Request, s session) {
	now := a.now()
	a.mu.Lock()
	for id, expires := range a.ended {
		if !now.Before(expires) {
			delete(a.ended, id)
		}
	}
	a.ended[s.id] = s.expires
	a.mu.Unlock()
	a.clearCookie(w, r, _sessionCookie)
}

// token is the token every form of a session carries.
func (a *auth) token(s session) string { return a.sign("form", s.id) }

// goodToken reports whether the form posted with r carries the session's
// token.
func (a *auth) goodToken(r *http.Request, s session) bool {
	return a.valid("form", s.id, r.PostFormValue(_tokenField))
}

// visitorToken returns the token of the sign-in form for this browser. A
// browser that has no visitor cookie yet gets one.
func (a *auth) visitorToken(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(_visitorCookie); err == nil {
		if id, _, ok := a.read("visitor", c.Value); ok {
			return a.sign("sign-in", id)
		}
	}
	id, expires := randomID(), a.now().Add(_visitorLifetime)
	a.setCookie(w, r, _visitorCookie, a.signed("visitor", id, expires), expires)
	return a.sign("sign-in", id)
}

// goodVisitorToken reports whether the sign-in form posted with r carries
// the token of the browser that posts it.
func (a *auth) goodVisitorToken(r *http.Request) bool {
	c, err := r.Cookie(_visitorCookie)
	if err != nil {
		return false
	}
	id, _, ok := a.read("visitor", c.Value)
	return ok && a.valid("sign-in", id, r.PostFormValue(_tokenField))
}

// check reports whether email and password are the account's. It takes
// the time of a bcrypt comparison whatever the email is.
func (a *auth) check(email, password string) bool {
	emailOK := subtle.ConstantTimeCompare([]byte(strings.ToLower(strings.TrimSpace(email))), []byte(strings.ToLower(a.email))) == 1
	passwordOK := bcrypt.CompareHashAndPassword(a.passwordHash, []byte(password)) == nil
	return emailOK && passwordOK
}

// blocked reports whether addr has used up its failed sign-ins for now.
func (a *auth) blocked(addr string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.recentFailures(addr)) >= MaxFailedSignIns
}

// failedSignIn counts one failed sign-in from addr.
func (a *auth) failedSignIn(addr string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failed[addr] = append(a.recentFailures(addr), a.now())
	// Addresses that have been quiet for a window are forgotten.
	for other := range a.failed {
		if other != addr && len(a.recentFailures(other)) == 0 {
			delete(a.failed, other)
		}
	}
}

// recentFailures drops addr's failures older than the window and returns
// the rest. The caller holds a.mu.
func (a *auth) recentFailures(addr string) []time.Time {
	cutoff := a.now().Add(-FailedSignInWindow)
	times := a.failed[addr]
	for len(times) > 0 && !times[0].After(cutoff) {
		times = times[1:]
	}
	a.failed[addr] = times
	return times
}

func (a *auth) setCookie(w http.ResponseWriter, r *http.Request, name, value string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", Expires: expires,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: overTLS(r),
	})
}

func (a *auth) clearCookie(w http.ResponseWriter, r *http.Request, name string) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: overTLS(r),
	})
}

// overTLS reports whether the browser reached the console over HTTPS,
// directly or through a proxy that says so. On kind it does not: the
// console is reached through a forwarded port.
func overTLS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// clientAddr is the address a request came from, without its port.
func clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
