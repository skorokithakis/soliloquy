package web

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/skorokithakis/soliloquy/internal/auth"
	"github.com/skorokithakis/soliloquy/internal/config"
	"github.com/skorokithakis/soliloquy/internal/db"
)

const (
	// googleCallbackPath is both the registered route and the cookie path of
	// the flow, so the cookie never travels with any other request.
	googleCallbackPath = "/login/google/callback"

	// Google's documented authorization and token endpoints. They are written
	// here rather than imported from golang.org/x/oauth2/google, because that
	// package also pulls in Cloud's compute metadata client for the
	// application-default credentials, which this app never uses.
	googleAuthURL  = "https://accounts.google.com/o/oauth2/auth"
	googleTokenURL = "https://oauth2.googleapis.com/token"

	// googleOAuthCookieName carries the state, PKCE verifier and intent from
	// the start request to the callback, so the server keeps no per-flow
	// state. A browser only needs it while it is on Google's consent page.
	googleOAuthCookieName = "google_oauth"
	// googleOAuthCookieLifetime is short because a sign-in that is left
	// unattended should not stay usable.
	googleOAuthCookieLifetime = 10 * time.Minute

	// googleIntentLogin links an existing member to the site. Sign-up with
	// Google is deliberately not offered: joining still needs a username and
	// a password.
	googleIntentLogin = "login"
	// googleIntentConnect links a Google account to the member who is already
	// logged in.
	googleIntentConnect = "connect"
)

// newGoogleOAuth builds the OAuth client for Google login. It returns nil when
// no client is configured, which leaves every Google route answering 404.
func newGoogleOAuth(cfg config.Config) *oauth2.Config {
	// Config.validate accepts both credentials or neither, so one empty value
	// means the feature is off.
	if cfg.GoogleClientID == "" {
		return nil
	}

	return &oauth2.Config{
		ClientID:     cfg.GoogleClientID,
		ClientSecret: cfg.GoogleClientSecret,
		Endpoint: oauth2.Endpoint{
			AuthURL:  googleAuthURL,
			TokenURL: googleTokenURL,
			// Google accepts the client credentials in the token request body,
			// and naming the style avoids the library's probe request, which
			// would need a second round trip against the fake server in tests.
			AuthStyle: oauth2.AuthStyleInParams,
		},
		RedirectURL: cfg.BaseURL + googleCallbackPath,
		// Only the ID token is needed. Asking for an email or a profile would
		// require explaining why nothing of it is stored.
		Scopes: []string{"openid"},
	}
}

// handleGoogleLogin starts the authorization code flow for a member who is
// signing in with a Google account that is already linked to theirs.
func (s *Server) handleGoogleLogin(w http.ResponseWriter, r *http.Request) {
	s.startGoogleFlow(w, r, googleIntentLogin)
}

// handleGoogleConnect starts the same flow to link a Google account to the
// member who is already logged in.
func (s *Server) handleGoogleConnect(w http.ResponseWriter, r *http.Request) {
	s.startGoogleFlow(w, r, googleIntentConnect)
}

// startGoogleFlow redirects to Google with a fresh state and PKCE verifier. The
// values are kept in a cookie for the callback to compare against; the database
// therefore needs no table of flows that are waiting for the user.
func (s *Server) startGoogleFlow(w http.ResponseWriter, r *http.Request, intent string) {
	if s.googleOAuth == nil {
		http.NotFound(w, r)
		return
	}

	state, err := auth.GenerateToken()
	if err != nil {
		s.serverError(w, err)
		return
	}

	// A connect flow is tied to the member who started it, so a callback that
	// arrives with another member's session cannot attach the Google account
	// to that person instead of the one who asked for it.
	var userID int64
	if intent == googleIntentConnect {
		userID = currentUser(r).ID
	}

	verifier := oauth2.GenerateVerifier()
	http.SetCookie(w, &http.Cookie{
		Name: googleOAuthCookieName,
		// The parts are dot-separated: state and verifier are URL-safe base64
		// and the user ID is decimal, so none can contain a dot. That keeps the
		// cookie free of quoting and of the parsing that JSON would need.
		Value:    strings.Join([]string{state, verifier, intent, strconv.FormatInt(userID, 10)}, "."),
		Path:     googleCallbackPath,
		MaxAge:   int(googleOAuthCookieLifetime / time.Second),
		HttpOnly: true,
		Secure:   s.secureCookies(),
		// Lax rather than Strict: the browser sends the cookie on Google's
		// top-level redirect back, which is a cross-site navigation.
		SameSite: http.SameSiteLaxMode,
	})

	http.Redirect(w, r, s.googleOAuth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier)), http.StatusSeeOther)
}

// handleGoogleCallback completes whichever flow the cookie names.
func (s *Server) handleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	if s.googleOAuth == nil {
		http.NotFound(w, r)
		return
	}

	cookie, err := r.Cookie(googleOAuthCookieName)
	if err != nil {
		// Without the cookie the intent is lost, so the error page has to
		// choose a destination from the session alone.
		s.googleStateError(w, r)
		return
	}
	s.clearGoogleFlowCookie(w)

	flow, ok := parseGoogleFlow(cookie.Value)
	query := r.URL.Query()
	if !ok || query.Get("state") != flow.state {
		s.googleStateError(w, r)
		return
	}

	// A connect flow belongs to the member who started it. The session can
	// expire or change in another tab while the member is on Google's page,
	// and a code obtained for one member must never be attached to another.
	if flow.intent == googleIntentConnect {
		if user := currentUser(r); user == nil || user.ID != flow.userID {
			s.googleFlowError(w, r, http.StatusBadRequest, googleIntentConnect, "Your session changed while connecting Google. Start again.")
			return
		}
	}

	if query.Get("error") != "" {
		// Google reports a cancelled or refused consent this way. The code is
		// not echoed: it is the provider's text, and the page only needs to
		// say that the attempt did not finish.
		s.googleFlowError(w, r, http.StatusUnauthorized, flow.intent, "Google sign-in was cancelled.")
		return
	}

	code := query.Get("code")
	if code == "" {
		s.googleFlowError(w, r, http.StatusBadRequest, flow.intent, "Google did not send an authorization code.")
		return
	}

	token, err := s.googleOAuth.Exchange(r.Context(), code, oauth2.VerifierOption(flow.verifier))
	if err != nil {
		slog.Error("exchange Google authorization code", "error", err)
		s.googleFlowError(w, r, http.StatusBadGateway, flow.intent, "Google sign-in failed. Try again.")
		return
	}

	subject, err := googleSubject(token, s.googleOAuth.ClientID, s.now())
	if err != nil {
		slog.Error("validate Google ID token", "error", err)
		s.googleFlowError(w, r, http.StatusBadGateway, flow.intent, "Google sign-in failed. Try again.")
		return
	}

	if flow.intent == googleIntentConnect {
		s.finishGoogleConnect(w, r, subject)
		return
	}
	s.finishGoogleLogin(w, r, subject)
}

// finishGoogleLogin starts a session for the member the Google account is
// linked to. It counts the attempt in the login metrics, so a dashboard that
// watches failed logins sees a Google failure too.
func (s *Server) finishGoogleLogin(w http.ResponseWriter, r *http.Request, subject string) {
	user, err := s.db.ActiveUserByGoogleSubject(r.Context(), subject)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if user == nil {
		s.metrics.logins.WithLabelValues(metricsResultFailure).Inc()
		s.googleFlowError(w, r, http.StatusUnauthorized, googleIntentLogin, "No account is linked to this Google account.")
		return
	}

	if err := s.startSession(w, r, user.ID, s.now()); err != nil {
		s.serverError(w, err)
		return
	}

	s.metrics.logins.WithLabelValues(metricsResultSuccess).Inc()
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// finishGoogleConnect stores the subject on the logged-in member's account. The
// callback has already checked that the session belongs to the member who
// started the flow.
func (s *Server) finishGoogleConnect(w http.ResponseWriter, r *http.Request, subject string) {
	user := currentUser(r)

	// The lookup shows the friendly error for a subject that an active member
	// already has. The update below catches disabled members, whose links stay
	// in the unique index but are hidden from this lookup.
	linked, err := s.db.ActiveUserByGoogleSubject(r.Context(), subject)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if linked != nil && linked.ID != user.ID {
		s.renderAccountError(w, r, accountSectionLogin, http.StatusBadRequest, "That Google account is linked to another member.")
		return
	}

	err = s.db.SetGoogleSubject(r.Context(), user.ID, subject)
	switch {
	case errors.Is(err, db.ErrGoogleSubjectTaken):
		s.renderAccountError(w, r, accountSectionLogin, http.StatusBadRequest, "That Google account is linked to another member.")
		return
	case errors.Is(err, db.ErrUserDeleted):
		// The account was deleted during this request. Rendering the login
		// page of the account area would use the stale user and could create a
		// new feed token, so send the browser to the login page instead.
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	case err != nil:
		s.serverError(w, err)
		return
	}

	http.Redirect(w, r, "/account/login", http.StatusSeeOther)
}

// handleGoogleDisconnect removes the member's Google link. They keep their
// password, which is why losing the link never locks anyone out.
func (s *Server) handleGoogleDisconnect(w http.ResponseWriter, r *http.Request) {
	if s.googleOAuth == nil {
		http.NotFound(w, r)
		return
	}

	if err := s.db.ClearGoogleSubject(r.Context(), currentUser(r).ID); err != nil {
		s.serverError(w, err)
		return
	}

	http.Redirect(w, r, "/account/login", http.StatusSeeOther)
}

// googleFlow is the pending sign-in that the cookie carries.
type googleFlow struct {
	state    string
	verifier string
	intent   string
	// userID is the member who started a connect flow. It is 0 for a login,
	// which has no session to bind the flow to.
	userID int64
}

// parseGoogleFlow splits and checks a cookie value. The intent decides whether
// a user ID belongs in it, and an unknown intent is rejected, so a corrupt or
// edited cookie cannot fall through to a default branch in the callback.
func parseGoogleFlow(value string) (googleFlow, bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 4 {
		return googleFlow{}, false
	}

	userID, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || userID < 0 {
		return googleFlow{}, false
	}

	flow := googleFlow{state: parts[0], verifier: parts[1], intent: parts[2], userID: userID}
	if flow.state == "" || flow.verifier == "" {
		return googleFlow{}, false
	}

	switch flow.intent {
	case googleIntentLogin:
		if flow.userID != 0 {
			return googleFlow{}, false
		}
	case googleIntentConnect:
		if flow.userID == 0 {
			return googleFlow{}, false
		}
	default:
		return googleFlow{}, false
	}
	return flow, true
}

// clearGoogleFlowCookie expires the flow cookie at the end of the callback, so
// a replayed callback finds no state.
func (s *Server) clearGoogleFlowCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     googleOAuthCookieName,
		Value:    "",
		Path:     googleCallbackPath,
		Expires:  time.Unix(1, 0),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.secureCookies(),
		SameSite: http.SameSiteLaxMode,
	})
}

// googleStateError rejects a callback whose state cookie is missing or does not
// match. The intent cannot be trusted without the cookie, so the page is chosen
// by whether the visitor has a session: an error on the account login page
// would otherwise send a signed-out visitor to a page behind the login.
func (s *Server) googleStateError(w http.ResponseWriter, r *http.Request) {
	const message = "Your Google sign-in link has expired. Start again."
	if currentUser(r) != nil {
		s.renderAccountError(w, r, accountSectionLogin, http.StatusBadRequest, message)
		return
	}
	s.renderStatus(w, http.StatusBadRequest, "login", loginPageData{
		PageData: s.pageDataWithError(r, "Log in", message),
		Host:     s.baseHost,
	})
}

// googleFlowError shows a failed Google sign-in on the page that started it:
// the login page for a sign-in and the account login page for a connection,
// which also keeps the member's session and the rest of that page in place.
func (s *Server) googleFlowError(w http.ResponseWriter, r *http.Request, status int, intent, message string) {
	if intent == googleIntentConnect {
		if currentUser(r) == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		s.renderAccountError(w, r, accountSectionLogin, status, message)
		return
	}

	s.renderStatus(w, status, "login", loginPageData{
		PageData: s.pageDataWithError(r, "Log in", message),
		Host:     s.baseHost,
	})
}

// googleClaims holds the ID token fields this app checks.
type googleClaims struct {
	Issuer   string          `json:"iss"`
	Audience json.RawMessage `json:"aud"`
	Expires  int64           `json:"exp"`
	Subject  string          `json:"sub"`
}

// googleSubject returns the subject of the ID token in the token response.
//
// The signature is not verified. The token came straight from Google's token
// endpoint over TLS in a request this app made, which OIDC Core 3.1.3.7 says
// makes the transport the authenticity guarantee. The claims that decide who
// the caller is are still checked, so a token for another client or an expired
// one cannot be replayed here.
func googleSubject(token *oauth2.Token, clientID string, now time.Time) (string, error) {
	raw, ok := token.Extra("id_token").(string)
	if !ok || raw == "" {
		return "", errors.New("the token response has no id_token")
	}

	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", errors.New("the id_token is not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("decode id_token payload: %w", err)
	}

	var claims googleClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", fmt.Errorf("parse id_token claims: %w", err)
	}

	// Google has used both forms of the issuer, so both are accepted.
	if claims.Issuer != "accounts.google.com" && claims.Issuer != "https://accounts.google.com" {
		return "", fmt.Errorf("unexpected id_token issuer %q", claims.Issuer)
	}
	if !audienceMatches(claims.Audience, clientID) {
		return "", fmt.Errorf("id_token audience %s is not the client ID", claims.Audience)
	}
	if claims.Expires == 0 || !now.Before(time.Unix(claims.Expires, 0)) {
		return "", errors.New("the id_token has expired")
	}
	if claims.Subject == "" {
		return "", errors.New("the id_token has no subject")
	}

	return claims.Subject, nil
}

// audienceMatches reports whether the ID token was issued for clientID and
// nobody else. OIDC allows the aud claim to be one string or an array, and
// Google sends one string today. A token shared by several audiences is not
// proof that this client is the one it was minted for, so an array is accepted
// only when the client ID is its only element.
func audienceMatches(raw json.RawMessage, clientID string) bool {
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return single == clientID
	}

	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		return false
	}
	return len(many) == 1 && many[0] == clientID
}
