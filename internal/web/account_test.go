package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestAccountPageShowsDetails(t *testing.T) {
	server := newTestServer(t)
	admin := createTestUser(t, server, "admin", true)
	bob := createInvitedTestUser(t, server, "bob", false, admin)
	createInvitedTestUser(t, server, "carol", false, bob)
	cookie := signIn(t, server, bob)

	body := doRequest(t, server, http.MethodGet, "/account", nil, cookie, "").Body.String()
	for _, want := range []string{
		"whoami",
		"bob",
		"user",
		bob.CreatedAt.Format("2006-01-02"),
		"invited by",
		"admin",
		"1 person",
		"see the tree",
		"this browser",
		"(fixed)",
		"Who you are on the forum.",
		`class="toc"`,
		`href="/account/appearance"`,
		`aria-current="page"`,
		`<section id="profile"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("profile page does not contain %q", want)
		}
	}
	for _, unwanted := range []string{
		`<section id="appearance"`,
		`<section id="notifications"`,
		`<section id="login"`,
		`<section id="feeds"`,
		`<section id="delete"`,
	} {
		if strings.Contains(body, unwanted) {
			t.Errorf("profile page contains other card %q", unwanted)
		}
	}
}

func TestAccountPagesShowOneCardAndMenu(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	pages := []struct {
		path    string
		section string
	}{
		{"/account", accountSectionProfile},
		{"/account/appearance", accountSectionAppearance},
		{"/account/notifications", accountSectionNotifications},
		{"/account/login", accountSectionLogin},
		{"/account/feeds", accountSectionFeeds},
		{"/account/delete", accountSectionDelete},
	}
	allSections := make([]string, 0, len(pages))
	for _, page := range pages {
		allSections = append(allSections, page.section)
	}

	for _, page := range pages {
		body := doRequest(t, server, http.MethodGet, page.path, nil, cookie, "").Body.String()
		if got := strings.Count(body, "<section id="); got != 1 {
			t.Errorf("%s has %d cards, want 1", page.path, got)
		}
		if !strings.Contains(body, `<section id="`+page.section+`"`) {
			t.Errorf("%s does not show the %s card", page.path, page.section)
		}
		for _, other := range allSections {
			if other == page.section {
				continue
			}
			if strings.Contains(body, `<section id="`+other+`"`) {
				t.Errorf("%s also shows the %s card", page.path, other)
			}
		}

		heading := `<h1 class="pt"><span class="p">~/</span>account`
		if page.section != accountSectionProfile {
			heading += "/" + page.section
		}
		heading += `</h1>`
		if !strings.Contains(body, heading) {
			t.Errorf("%s has the wrong heading, want %q", page.path, heading)
		}
		if !strings.Contains(body, `<form class="inline-form" method="post" action="/logout">`) {
			t.Errorf("%s has no log out button", page.path)
		}
		for _, href := range []string{"/account", "/account/appearance", "/account/notifications", "/account/login", "/account/feeds", "/account/delete"} {
			if !strings.Contains(body, `href="`+href+`"`) {
				t.Errorf("%s menu is missing %s", page.path, href)
			}
		}
		active := `<a href="` + page.path + `" aria-current="page">`
		if page.section == accountSectionDelete {
			active = `<a href="/account/delete" class="red" aria-current="page">`
		}
		if !strings.Contains(body, active) {
			t.Errorf("%s does not mark its menu entry as current", page.path)
		}
	}
}

func TestAccountFormErrorsStayOnOwningPage(t *testing.T) {
	server := newTestServer(t)
	admin := createTestUser(t, server, "admin", true)
	cookie := signIn(t, server, admin)

	tests := []struct {
		name    string
		path    string
		form    url.Values
		section string
		message string
	}{
		{
			name:    "about",
			path:    "/account/about",
			form:    url.Values{"body": {strings.Repeat("a", maxAboutLength+1)}},
			section: accountSectionProfile,
			message: "About must be 5000 characters or fewer.",
		},
		{
			name:    "theme",
			path:    "/account/theme",
			form:    url.Values{"theme": {"sepia"}},
			section: accountSectionAppearance,
			message: "Choose auto, light or dark.",
		},
		{
			name: "ntfy",
			path: "/account/notifications",
			form: url.Values{
				"ntfy_url":     {"http://ntfy.sh/topic"},
				"ntfy_replies": {"on"},
			},
			section: accountSectionNotifications,
			message: "absolute https ntfy topic URL",
		},
		{
			name: "password",
			path: "/password",
			form: url.Values{
				"current_password": {"wrong"},
				"new_password":     {"newpassword123"},
				"confirm_password": {"newpassword123"},
			},
			section: accountSectionLogin,
			message: "Current password is incorrect.",
		},
		{
			name:    "delete",
			path:    "/account/delete",
			form:    url.Values{"username": {"wrong"}},
			section: accountSectionDelete,
			message: "Type your username to confirm.",
		},
	}

	allSections := []string{
		accountSectionProfile,
		accountSectionAppearance,
		accountSectionNotifications,
		accountSectionLogin,
		accountSectionFeeds,
		accountSectionDelete,
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := postForm(t, server, test.path, test.form, cookie)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
			}
			body := response.Body.String()
			if !strings.Contains(body, test.message) {
				t.Errorf("error message %q is missing", test.message)
			}
			if strings.Count(body, "<section id=") != 1 || !strings.Contains(body, `<section id="`+test.section+`"`) {
				t.Errorf("error does not re-render only the %s card", test.section)
			}
			for _, other := range allSections {
				if other != test.section && strings.Contains(body, `<section id="`+other+`"`) {
					t.Errorf("error page also shows the %s card", other)
				}
			}
		})
	}
}

func TestAPIDocsPageRequiresLogin(t *testing.T) {
	server := newTestServer(t)
	setPublic(t, server, true)

	response := doRequest(t, server, http.MethodGet, "/account/api", nil, nil, "")
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/login" {
		t.Errorf("status = %d, Location = %q; want a login redirect", response.Code, response.Header().Get("Location"))
	}
}

func TestAPIDocsPageShowsTokenizedURLs(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	body := doRequest(t, server, http.MethodGet, "/account/api", nil, cookie, "").Body.String()

	stored, err := server.db.UserByID(context.Background(), alice.ID)
	if err != nil || stored == nil {
		t.Fatalf("load user: %v", err)
	}
	token := stored.FeedToken
	if token == "" {
		t.Fatal("viewing the API page did not create a feed token")
	}

	for _, want := range []string{
		testBaseURL + "/api/threads?token=" + token,
		testBaseURL + "/api/threads/{id}?token=" + token,
		"GET /api/threads",
		"has_next",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("API page does not contain %q", want)
		}
	}

	// The pattern is documentation, not a second link.
	if strings.Contains(body, `href="`+testBaseURL+`/api/threads/{id}?token=`+token+`"`) {
		t.Error("API page links to the thread ID pattern")
	}
}

func TestAccountPageLinksToAPIDocs(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	body := doRequest(t, server, http.MethodGet, "/account/feeds", nil, cookie, "").Body.String()
	if !strings.Contains(body, `href="/account/api"`) || !strings.Contains(body, "API documentation") {
		t.Error("feeds page does not link to the API documentation")
	}
}

func TestAccountThemeSetting(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	response := postForm(t, server, "/account/theme", url.Values{"theme": {"dark"}}, cookie)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/account/appearance" {
		t.Fatalf("theme status = %d, Location = %q", response.Code, response.Header().Get("Location"))
	}

	stored, err := server.db.UserByID(context.Background(), alice.ID)
	if err != nil || stored == nil || stored.Theme != "dark" {
		t.Fatalf("stored theme = %+v, err = %v", stored, err)
	}

	for _, path := range []string{"/account", "/"} {
		body := doRequest(t, server, http.MethodGet, path, nil, cookie, "").Body.String()
		if !strings.Contains(body, `<html lang="en" class="sq dark">`) {
			t.Errorf("%s does not use the dark theme class", path)
		}
	}
	body := doRequest(t, server, http.MethodGet, "/account/appearance", nil, cookie, "").Body.String()
	if !strings.Contains(body, `value="dark" checked`) {
		t.Error("appearance page does not mark dark as the selected theme")
	}

	response = postForm(t, server, "/account/theme", url.Values{"theme": {"sepia"}}, cookie)
	if response.Code != http.StatusBadRequest {
		t.Errorf("invalid theme status = %d, want %d", response.Code, http.StatusBadRequest)
	}
	if body := response.Body.String(); !strings.Contains(body, `<section id="appearance"`) || !strings.Contains(body, "Choose auto, light or dark.") {
		t.Error("invalid theme error does not re-render the appearance page")
	}
	stored, err = server.db.UserByID(context.Background(), alice.ID)
	if err != nil || stored == nil || stored.Theme != "dark" {
		t.Errorf("invalid theme changed the stored value: %+v, %v", stored, err)
	}
}

func TestPasswordPageRedirectsToLogin(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	response := doRequest(t, server, http.MethodGet, "/password", nil, cookie, "")
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/account/login" {
		t.Errorf("status = %d, Location = %q; want redirect to /account/login", response.Code, response.Header().Get("Location"))
	}
}

func TestAccountAboutSavesAndValidatesLength(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	body := doRequest(t, server, http.MethodGet, "/account", nil, cookie, "").Body.String()
	for _, want := range []string{
		`action="/account/about"`,
		`<textarea name="body" rows="6" maxlength="5000" aria-label="About"></textarea>`,
		`data-counter>0 / 5000<`,
		`data-tabs`,
		`data-preview`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("account page does not contain %q", want)
		}
	}

	// The limit counts characters, not bytes: 5000 two-byte characters fit.
	long := strings.Repeat("é", maxAboutLength)
	response := postForm(t, server, "/account/about", url.Values{"body": {long}}, cookie)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/account" {
		t.Fatalf("save status = %d, Location = %q", response.Code, response.Header().Get("Location"))
	}
	stored, err := server.db.UserByID(context.Background(), alice.ID)
	if err != nil || stored == nil {
		t.Fatalf("UserByID: %v", err)
	}
	if stored.About != long {
		t.Errorf("stored about length = %d, want %d", len(stored.About), len(long))
	}

	// One character more is refused, shown back in the editor, and not stored.
	tooLong := long + "é"
	response = postForm(t, server, "/account/about", url.Values{"body": {tooLong}}, cookie)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("too long status = %d, want %d", response.Code, http.StatusBadRequest)
	}
	body = response.Body.String()
	if !strings.Contains(body, "About must be 5000 characters or fewer.") {
		t.Error("too long error is missing")
	}
	if !strings.Contains(body, `aria-label="About">`+tooLong+`</textarea>`) {
		t.Error("rejected about text is not shown back in the editor")
	}
	stored, err = server.db.UserByID(context.Background(), alice.ID)
	if err != nil || stored == nil {
		t.Fatalf("UserByID: %v", err)
	}
	if stored.About != long {
		t.Errorf("rejected save changed the stored about text")
	}

	// Line breaks arrive as CRLF and are stored as LF. Three lines of 1666
	// characters with two breaks come to exactly 5000; with CRLF breaks the
	// request carries 5004, which must still be accepted.
	lines := []string{strings.Repeat("a", 1666), strings.Repeat("b", 1666), strings.Repeat("c", 1666)}
	response = postForm(t, server, "/account/about", url.Values{"body": {strings.Join(lines, "\r\n")}}, cookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("CRLF save status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	stored, err = server.db.UserByID(context.Background(), alice.ID)
	if err != nil || stored == nil {
		t.Fatalf("UserByID: %v", err)
	}
	if stored.About != strings.Join(lines, "\n") {
		t.Errorf("stored about length = %d, want 5000 with LF breaks", len(stored.About))
	}

	// A blank save removes the text; text that is merely padded is kept as
	// written.
	response = postForm(t, server, "/account/about", url.Values{"body": {" \n "}}, cookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("clear status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	stored, err = server.db.UserByID(context.Background(), alice.ID)
	if err != nil || stored == nil {
		t.Fatalf("UserByID: %v", err)
	}
	if stored.About != "" {
		t.Errorf("blank save stored %q, want empty", stored.About)
	}

	padded := "  padded  "
	response = postForm(t, server, "/account/about", url.Values{"body": {padded}}, cookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("padded save status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	stored, err = server.db.UserByID(context.Background(), alice.ID)
	if err != nil || stored == nil {
		t.Fatalf("UserByID: %v", err)
	}
	if stored.About != padded {
		t.Errorf("padded save stored %q, want %q", stored.About, padded)
	}
}
