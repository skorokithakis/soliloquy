package web

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/skorokithakis/soliloquy/internal/config"
)

const (
	testGoogleClientID     = "test-client-id"
	testGoogleClientSecret = "test-client-secret"
	fakeGoogleCode         = "fake-authorization-code"
)

// fakeGoogle stands in for Google's authorization and token endpoints. It
// checks the request the way Google would and signs an ID token for the subject
// the test chose, so the flow can be exercised without the network.
type fakeGoogle struct {
	t        *testing.T
	server   *httptest.Server
	clientID string
	secret   string
	// subject is the Google account the id_token names.
	subject string
	// issuer and expires build the id_token. A test changes them to break one
	// check at a time.
	issuer  string
	expires time.Time
	// challenge is the PKCE code challenge the authorization request carried.
	challenge string
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	t.Helper()

	fake := &fakeGoogle{
		t:        t,
		clientID: testGoogleClientID,
		secret:   testGoogleClientSecret,
		subject:  "google-subject-alice",
		issuer:   "https://accounts.google.com",
		expires:  time.Now().Add(time.Hour),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth", fake.handleAuth)
	mux.HandleFunc("POST /token", fake.handleToken)
	fake.server = httptest.NewServer(mux)
	t.Cleanup(fake.server.Close)

	return fake
}

func (f *fakeGoogle) handleAuth(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	for _, check := range []struct {
		name string
		got  string
		want string
	}{
		{"response_type", query.Get("response_type"), "code"},
		{"client_id", query.Get("client_id"), f.clientID},
		{"redirect_uri", query.Get("redirect_uri"), testBaseURL + googleCallbackPath},
		{"scope", query.Get("scope"), "openid"},
		{"code_challenge_method", query.Get("code_challenge_method"), "S256"},
	} {
		if check.got != check.want {
			f.t.Errorf("authorization request %s = %q, want %q", check.name, check.got, check.want)
		}
	}

	f.challenge = query.Get("code_challenge")
	state := query.Get("state")
	if f.challenge == "" || state == "" {
		f.t.Error("authorization request has no code challenge or state")
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	redirect, err := url.Parse(query.Get("redirect_uri"))
	if err != nil {
		f.t.Errorf("parse redirect_uri: %v", err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	values := redirect.Query()
	values.Set("code", fakeGoogleCode)
	values.Set("state", state)
	redirect.RawQuery = values.Encode()

	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

func (f *fakeGoogle) handleToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		f.t.Errorf("parse token request: %v", err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	for _, check := range []struct {
		name string
		got  string
		want string
	}{
		{"grant_type", r.Form.Get("grant_type"), "authorization_code"},
		{"code", r.Form.Get("code"), fakeGoogleCode},
		{"client_id", r.Form.Get("client_id"), f.clientID},
		{"client_secret", r.Form.Get("client_secret"), f.secret},
		{"redirect_uri", r.Form.Get("redirect_uri"), testBaseURL + googleCallbackPath},
	} {
		if check.got != check.want {
			f.t.Errorf("token request %s = %q, want %q", check.name, check.got, check.want)
		}
	}

	sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
	if got := base64.RawURLEncoding.EncodeToString(sum[:]); got != f.challenge {
		f.t.Errorf("token request code_verifier gives challenge %q, want %q", got, f.challenge)
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{
		"access_token": "fake-access-token",
		"token_type":   "Bearer",
		"expires_in":   3600,
		"id_token":     f.idToken(),
	}); err != nil {
		f.t.Errorf("write token response: %v", err)
	}
}

func (f *fakeGoogle) idToken() string {
	claims, err := json.Marshal(map[string]any{
		"iss": f.issuer,
		"aud": f.clientID,
		"exp": f.expires.Unix(),
		"sub": f.subject,
	})
	if err != nil {
		f.t.Fatalf("marshal id_token claims: %v", err)
	}

	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	signature := base64.RawURLEncoding.EncodeToString([]byte("signature"))
	return header + "." + base64.RawURLEncoding.EncodeToString(claims) + "." + signature
}

// authorize walks the consent page the way a browser would and returns the
// callback URL Google redirects to.
func (f *fakeGoogle) authorize(t *testing.T, authURL string) string {
	t.Helper()

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Get(authURL)
	if err != nil {
		t.Fatalf("get consent page: %v", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusFound {
		t.Fatalf("consent page status = %d, want %d", response.StatusCode, http.StatusFound)
	}
	return response.Header.Get("Location")
}

// newGoogleServer builds a server with Google login on and pointed at a fake
// Google.
func newGoogleServer(t *testing.T) (*Server, *fakeGoogle) {
	t.Helper()

	fake := newFakeGoogle(t)
	server, err := NewServer(newTestDatabase(t), config.Config{
		BaseURL:            testBaseURL,
		GoogleClientID:     testGoogleClientID,
		GoogleClientSecret: testGoogleClientSecret,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(server.waitBackground)

	server.googleOAuth.Endpoint.AuthURL = fake.server.URL + "/auth"
	server.googleOAuth.Endpoint.TokenURL = fake.server.URL + "/token"

	return server, fake
}

// startGoogleFlow posts to a start route and returns the consent page URL and
// the flow cookie the server set.
func startGoogleFlow(t *testing.T, server *Server, path string, session *http.Cookie) (string, *http.Cookie) {
	t.Helper()

	response := doRequest(t, server, http.MethodPost, path, nil, session, testBaseURL)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("%s status = %d, want %d", path, response.Code, http.StatusSeeOther)
	}

	authURL := response.Header().Get("Location")
	if !strings.HasPrefix(authURL, "http") {
		t.Fatalf("%s Location = %q, want an absolute URL", path, authURL)
	}
	return authURL, responseFlowCookie(t, response)
}

func responseFlowCookie(t *testing.T, response *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()

	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == googleOAuthCookieName && cookie.Value != "" {
			return cookie
		}
	}
	t.Fatal("response did not set the Google flow cookie")
	return nil
}

// doGoogleCallback requests a callback URL with the cookies the browser would
// send. The flow cookie belongs to the callback path, so it travels with the
// session cookie here just as it does in a browser.
func doGoogleCallback(t *testing.T, server *Server, callbackURL string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()

	parsed, err := url.Parse(callbackURL)
	if err != nil {
		t.Fatalf("parse callback URL %q: %v", callbackURL, err)
	}

	request := httptest.NewRequest(http.MethodGet, parsed.RequestURI(), nil)
	for _, cookie := range cookies {
		if cookie != nil {
			request.AddCookie(cookie)
		}
	}

	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	return response
}

func hasSessionCookie(response *httptest.ResponseRecorder) bool {
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == sessionCookieName && cookie.Value != "" {
			return true
		}
	}
	return false
}

func TestGoogleLoginFlow(t *testing.T) {
	server, fake := newGoogleServer(t)
	user := createTestUser(t, server, "alice", false)
	if err := server.db.SetGoogleSubject(context.Background(), user.ID, fake.subject); err != nil {
		t.Fatalf("link Google account: %v", err)
	}

	authURL, flowCookie := startGoogleFlow(t, server, "/login/google", nil)
	if flowCookie.Path != googleCallbackPath {
		t.Errorf("flow cookie path = %q, want %q", flowCookie.Path, googleCallbackPath)
	}
	if !flowCookie.HttpOnly {
		t.Error("flow cookie is not HttpOnly")
	}
	if flowCookie.MaxAge <= 0 || flowCookie.MaxAge > int(googleOAuthCookieLifetime/time.Second) {
		t.Errorf("flow cookie MaxAge = %d, want a short positive lifetime", flowCookie.MaxAge)
	}
	if flowCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("flow cookie SameSite = %v, want Lax", flowCookie.SameSite)
	}

	response := doGoogleCallback(t, server, fake.authorize(t, authURL), flowCookie)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/" {
		t.Fatalf("callback = %d, Location = %q; want %d, /", response.Code, response.Header().Get("Location"), http.StatusSeeOther)
	}

	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == googleOAuthCookieName && cookie.MaxAge >= 0 {
			t.Errorf("flow cookie after the callback = %#v, want it cleared", cookie)
		}
	}

	session := sessionCookie(t, response)
	response = doRequest(t, server, http.MethodGet, "/", nil, session, "")
	if response.Code != http.StatusOK {
		t.Fatalf("home page with the new session status = %d, want %d", response.Code, http.StatusOK)
	}
}

func TestGoogleConnectAndDisconnectFlow(t *testing.T) {
	server, fake := newGoogleServer(t)
	ctx := context.Background()
	user := createTestUser(t, server, "alice", false)
	session := signIn(t, server, user)

	authURL, flowCookie := startGoogleFlow(t, server, "/account/google/connect", session)
	response := doGoogleCallback(t, server, fake.authorize(t, authURL), session, flowCookie)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/account/login" {
		t.Fatalf("connect callback = %d, Location = %q; want %d, /account/login",
			response.Code, response.Header().Get("Location"), http.StatusSeeOther)
	}

	linked, err := server.db.ActiveUserByGoogleSubject(ctx, fake.subject)
	if err != nil || linked == nil || linked.ID != user.ID {
		t.Fatalf("linked user = %v, %v; want alice", linked, err)
	}

	response = postForm(t, server, "/account/google/disconnect", nil, session)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/account/login" {
		t.Fatalf("disconnect = %d, Location = %q; want %d, /account/login",
			response.Code, response.Header().Get("Location"), http.StatusSeeOther)
	}

	linked, err = server.db.ActiveUserByGoogleSubject(ctx, fake.subject)
	if err != nil || linked != nil {
		t.Fatalf("linked user after disconnect = %v, %v; want nil", linked, err)
	}
}

// TestGoogleConnectRejectsAnotherMembersSession starts a connect flow as one
// member and completes it with another member's session. The flow cookie
// carries the member who started it, so the callback must refuse to attach the
// Google account to whoever happens to be signed in.
func TestGoogleConnectRejectsAnotherMembersSession(t *testing.T) {
	server, fake := newGoogleServer(t)
	ctx := context.Background()
	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)

	aliceSession := signIn(t, server, alice)
	bobSession := signIn(t, server, bob)

	authURL, flowCookie := startGoogleFlow(t, server, "/account/google/connect", aliceSession)
	response := doGoogleCallback(t, server, fake.authorize(t, authURL), bobSession, flowCookie)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("callback status = %d, want %d", response.Code, http.StatusBadRequest)
	}
	if body := response.Body.String(); !strings.Contains(body, "Your session changed while connecting Google.") || !strings.Contains(body, `<section id="login"`) {
		t.Errorf("callback body does not show the session change on the login page: %q", body)
	}

	linked, err := server.db.ActiveUserByGoogleSubject(ctx, fake.subject)
	if err != nil || linked != nil {
		t.Errorf("Google account after the rejected callback = %v, %v; want nil", linked, err)
	}
	for _, member := range []struct {
		name string
		id   int64
	}{{"alice", alice.ID}, {"bob", bob.ID}} {
		user, err := server.db.UserByID(ctx, member.id)
		if err != nil || user == nil || user.GoogleSubject != "" {
			t.Errorf("%s after the rejected callback = %v, %v; want no Google link", member.name, user, err)
		}
	}
}

func TestGoogleCallbackRejectsBadState(t *testing.T) {
	server, _ := newGoogleServer(t)

	authURL, flowCookie := startGoogleFlow(t, server, "/login/google", nil)
	parsedAuthURL, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("parse consent URL: %v", err)
	}
	state := parsedAuthURL.Query().Get("state")

	// A callback with the right state but no cookie, the wrong state, a cookie
	// whose intent was edited, and a connect flow with no user ID must all
	// fail before Google is asked to exchange the code.
	tests := map[string]struct {
		cookie *http.Cookie
		state  string
	}{
		"no cookie":      {cookie: nil, state: state},
		"wrong state":    {cookie: flowCookie, state: "not-the-state"},
		"unknown intent": {cookie: &http.Cookie{Name: googleOAuthCookieName, Value: strings.Join([]string{state, "verifier", "other", "0"}, ".")}, state: state},
		"connect without user": {
			cookie: &http.Cookie{Name: googleOAuthCookieName, Value: strings.Join([]string{state, "verifier", googleIntentConnect, "0"}, ".")},
			state:  state,
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			values := url.Values{"code": {fakeGoogleCode}, "state": {test.state}}
			response := doGoogleCallback(t, server, googleCallbackPath+"?"+values.Encode(), test.cookie)
			if response.Code != http.StatusBadRequest {
				t.Errorf("callback status = %d, want %d", response.Code, http.StatusBadRequest)
			}
			if hasSessionCookie(response) {
				t.Error("rejected callback created a session")
			}
		})
	}
}

// TestGoogleCallbackReportsCancelledSignIn covers Google answering with an
// error instead of a code, which is what a member sees after pressing cancel on
// the consent page.
func TestGoogleCallbackReportsCancelledSignIn(t *testing.T) {
	server, _ := newGoogleServer(t)

	authURL, flowCookie := startGoogleFlow(t, server, "/login/google", nil)
	parsedAuthURL, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("parse consent URL: %v", err)
	}

	values := url.Values{
		"error": {"access_denied"},
		"state": {parsedAuthURL.Query().Get("state")},
	}
	response := doGoogleCallback(t, server, googleCallbackPath+"?"+values.Encode(), flowCookie)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("callback status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
	if body := response.Body.String(); !strings.Contains(body, "Google sign-in was cancelled.") {
		t.Errorf("callback body does not show the cancellation: %q", body)
	}
	if hasSessionCookie(response) {
		t.Error("cancelled sign-in created a session")
	}
}

func TestGoogleLoginRejectsUnlinkedSubject(t *testing.T) {
	server, fake := newGoogleServer(t)
	fake.subject = "google-subject-nobody"

	authURL, flowCookie := startGoogleFlow(t, server, "/login/google", nil)
	response := doGoogleCallback(t, server, fake.authorize(t, authURL), flowCookie)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("callback status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
	if body := response.Body.String(); !strings.Contains(body, "No account is linked to this Google account.") {
		t.Errorf("callback body does not show the unlinked error: %q", body)
	}
	if hasSessionCookie(response) {
		t.Error("unlinked Google account created a session")
	}
}

func TestGoogleLoginRejectsDisabledMember(t *testing.T) {
	server, fake := newGoogleServer(t)
	user := createTestUser(t, server, "alice", false)
	if err := server.db.SetGoogleSubject(context.Background(), user.ID, fake.subject); err != nil {
		t.Fatalf("link Google account: %v", err)
	}
	if _, err := server.db.DisableUser(context.Background(), user.ID, server.now()); err != nil {
		t.Fatalf("disable alice: %v", err)
	}

	authURL, flowCookie := startGoogleFlow(t, server, "/login/google", nil)
	response := doGoogleCallback(t, server, fake.authorize(t, authURL), flowCookie)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("callback status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
	if hasSessionCookie(response) {
		t.Error("disabled member logged in with Google")
	}
}

func TestGoogleConnectRejectsSubjectOfAnotherMember(t *testing.T) {
	server, fake := newGoogleServer(t)
	ctx := context.Background()

	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)
	if err := server.db.SetGoogleSubject(ctx, bob.ID, fake.subject); err != nil {
		t.Fatalf("link bob's Google account: %v", err)
	}

	session := signIn(t, server, alice)
	authURL, flowCookie := startGoogleFlow(t, server, "/account/google/connect", session)
	response := doGoogleCallback(t, server, fake.authorize(t, authURL), session, flowCookie)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("connect callback status = %d, want %d", response.Code, http.StatusBadRequest)
	}
	if body := response.Body.String(); !strings.Contains(body, "That Google account is linked to another member.") || !strings.Contains(body, `<section id="login"`) {
		t.Errorf("connect callback body does not show the conflict on the login page: %q", body)
	}

	linked, err := server.db.ActiveUserByGoogleSubject(ctx, fake.subject)
	if err != nil || linked == nil || linked.ID != bob.ID {
		t.Errorf("linked user after the failed connect = %v, %v; want bob", linked, err)
	}
}

// TestGoogleControlsFollowTheFeature checks that both pages offer Google login
// only when the server has a client. A button that leads to a 404 is worse than
// no button, so the flag has to reach the templates.
func TestGoogleControlsFollowTheFeature(t *testing.T) {
	t.Run("on", func(t *testing.T) {
		server, _ := newGoogleServer(t)
		user := createTestUser(t, server, "alice", false)
		session := signIn(t, server, user)

		login := doRequest(t, server, http.MethodGet, "/login", nil, nil, "").Body.String()
		if !strings.Contains(login, `action="/login/google"`) {
			t.Error("login page has no Google form")
		}

		account := doRequest(t, server, http.MethodGet, "/account/login", nil, session, "").Body.String()
		if !strings.Contains(account, `action="/account/google/connect"`) || !strings.Contains(account, "<h3>google</h3>") {
			t.Error("account login page has no Google block")
		}
	})

	t.Run("off", func(t *testing.T) {
		server := newTestServer(t)
		user := createTestUser(t, server, "alice", false)
		session := signIn(t, server, user)

		login := doRequest(t, server, http.MethodGet, "/login", nil, nil, "").Body.String()
		if strings.Contains(login, "/login/google") {
			t.Error("login page offers Google login without a client")
		}

		account := doRequest(t, server, http.MethodGet, "/account/login", nil, session, "").Body.String()
		if strings.Contains(account, "account/google") || strings.Contains(account, "<h3>google</h3>") {
			t.Error("account login page shows Google settings without a client")
		}
		if !strings.Contains(account, `href="/account/feeds"`) || strings.Contains(account, "google</a>") {
			t.Error("account login page menu changed with Google off")
		}
	})
}

// TestAccountPageShowsGoogleLinkState covers the two states of the Google
// section. The page reads the link from the user it loaded for the request, so
// this fails if a connect does not reach the page that follows it.
func TestAccountPageShowsGoogleLinkState(t *testing.T) {
	server, _ := newGoogleServer(t)
	user := createTestUser(t, server, "alice", false)
	session := signIn(t, server, user)

	page := func() string {
		t.Helper()
		return doRequest(t, server, http.MethodGet, "/account/login", nil, session, "").Body.String()
	}

	body := page()
	if !strings.Contains(body, `action="/account/google/connect"`) {
		t.Error("unlinked account login page has no Connect Google button")
	}
	if !strings.Contains(body, ">not connected</span>") {
		t.Error("unlinked account login page does not say the account is not connected")
	}

	if err := server.db.SetGoogleSubject(context.Background(), user.ID, "google-subject-alice"); err != nil {
		t.Fatalf("link Google account: %v", err)
	}

	body = page()
	if !strings.Contains(body, `action="/account/google/disconnect"`) {
		t.Error("linked account login page has no Disconnect button")
	}
	if !strings.Contains(body, ">connected</span>") {
		t.Error("linked account login page does not say the account is connected")
	}
	if strings.Contains(body, `action="/account/google/connect"`) {
		t.Error("linked account login page still offers to connect")
	}
}

func TestGoogleRoutesAreOffWithoutCredentials(t *testing.T) {
	server := newTestServer(t)
	session := signIn(t, server, createTestUser(t, server, "alice", false))

	tests := []struct {
		method string
		path   string
		cookie *http.Cookie
	}{
		{method: http.MethodPost, path: "/login/google"},
		{method: http.MethodGet, path: googleCallbackPath},
		{method: http.MethodPost, path: "/account/google/connect", cookie: session},
		{method: http.MethodPost, path: "/account/google/disconnect", cookie: session},
	}

	for _, test := range tests {
		response := doRequest(t, server, test.method, test.path, nil, test.cookie, testBaseURL)
		if response.Code != http.StatusNotFound {
			t.Errorf("%s %s status = %d, want %d", test.method, test.path, response.Code, http.StatusNotFound)
		}
	}
}

// TestGoogleSubjectChecks covers the id_token checks separately from the flow,
// because each broken claim is a way for a token from somewhere else to be
// accepted.
func TestGoogleSubjectChecks(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()

	tokenWith := func(claims map[string]any) *oauth2.Token {
		payload, err := json.Marshal(claims)
		if err != nil {
			t.Fatalf("marshal claims: %v", err)
		}
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
		signature := base64.RawURLEncoding.EncodeToString([]byte("signature"))
		idToken := header + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + signature
		return (&oauth2.Token{}).WithExtra(map[string]any{"id_token": idToken})
	}

	valid := map[string]any{
		"iss": "https://accounts.google.com",
		"aud": testGoogleClientID,
		"exp": now.Add(time.Minute).Unix(),
		"sub": "subject",
	}

	tests := []struct {
		name    string
		claims  map[string]any
		wantErr bool
	}{
		{name: "valid", claims: valid},
		{name: "issuer without scheme", claims: map[string]any{
			"iss": "accounts.google.com", "aud": testGoogleClientID, "exp": valid["exp"], "sub": "subject",
		}},
		{name: "audience list", wantErr: true, claims: map[string]any{
			"iss": "https://accounts.google.com", "aud": []string{"other", testGoogleClientID}, "exp": valid["exp"], "sub": "subject",
		}},
		{name: "audience single-element list", claims: map[string]any{
			"iss": "https://accounts.google.com", "aud": []string{testGoogleClientID}, "exp": valid["exp"], "sub": "subject",
		}},
		{name: "wrong issuer", wantErr: true, claims: map[string]any{
			"iss": "https://example.com", "aud": testGoogleClientID, "exp": valid["exp"], "sub": "subject",
		}},
		{name: "wrong audience", wantErr: true, claims: map[string]any{
			"iss": "https://accounts.google.com", "aud": "someone-else", "exp": valid["exp"], "sub": "subject",
		}},
		{name: "expired", wantErr: true, claims: map[string]any{
			"iss": "https://accounts.google.com", "aud": testGoogleClientID, "exp": now.Add(-time.Minute).Unix(), "sub": "subject",
		}},
		{name: "no expiry", wantErr: true, claims: map[string]any{
			"iss": "https://accounts.google.com", "aud": testGoogleClientID, "sub": "subject",
		}},
		{name: "no subject", wantErr: true, claims: map[string]any{
			"iss": "https://accounts.google.com", "aud": testGoogleClientID, "exp": valid["exp"],
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			subject, err := googleSubject(tokenWith(test.claims), testGoogleClientID, now)
			if test.wantErr {
				if err == nil {
					t.Fatalf("googleSubject accepted the token and returned %q", subject)
				}
				return
			}
			if err != nil || subject != "subject" {
				t.Errorf("googleSubject = %q, %v; want %q", subject, err, "subject")
			}
		})
	}

	if _, err := googleSubject((&oauth2.Token{}).WithExtra(map[string]any{}), testGoogleClientID, now); err == nil {
		t.Error("googleSubject accepted a token response without an id_token")
	}
}
