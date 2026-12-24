package apis_test

// Who may do what to whom, asked the way a browser asks it: a session cookie,
// the real middleware, the real endpoints.

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hushkey-app/guard/internal/auth"
	"github.com/hushkey-app/guard/internal/config"
	"github.com/hushkey-app/guard/internal/telemetry"
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis"
	apiconfig "github.com/hushkey-app/guard/server/apis/config"
	apimembers "github.com/hushkey-app/guard/server/apis/members"
	apisignin "github.com/hushkey-app/guard/server/apis/signin"
	apistore "github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

type people struct {
	t     *testing.T
	store *telemetry.Store
	url   string
}

// peopled is an instance with sign-in on, whose super admin is ana.
func peopled(t *testing.T) people {
	t.Helper()
	// Saving a setting mirrors it into a development .env, and this is not one.
	t.Setenv("GUARD_DOTENV", "0")
	for _, name := range []string{"GUARD_ADMIN_EMAIL", "GUARD_GOOGLE_CLIENT_ID", "GUARD_GOOGLE_CLIENT_SECRET"} {
		t.Setenv(name, "")
	}
	store := telemetry.NewStore(100)
	service, err := auth.New(store, auth.Config{
		Google: auth.Google{ClientID: "id", ClientSecret: "secret"},
		Admins: []string{"ana@example.com"}, APIToken: "token", BaseURL: "https://guard.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	settings, err := config.Load(store)
	if err != nil {
		t.Fatal(err)
	}
	apistore.Use(store)
	apisignin.Use(service)
	apiconfig.Use(settings)
	mux := http.NewServeMux()
	api.Register(mux, api.Config{Authorize: service.Authorize}, apis.FsApiRoutes()...)
	srv := httptest.NewServer(service.Guard(mux))
	t.Cleanup(func() {
		srv.Close()
		apisignin.Use(nil)
		apiconfig.Use(nil)
		store.Close()
	})
	return people{t: t, store: store, url: srv.URL}
}

// signedIn puts a session in the database the way a sign-in does, and answers
// with its cookie.
func (p people) signedIn(email string) string {
	p.t.Helper()
	hash := sha256.Sum256([]byte(email))
	if err := p.store.CreateSession(model.Session{
		Hash: hash[:], Provider: model.ProviderGoogle, Subject: email, Email: email,
		Name: "Somebody", Picture: "https://pictures.test/" + email, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		p.t.Fatal(err)
	}
	return email
}

func (p people) as(cookie, method, path, body string, into any) (int, string) {
	p.t.Helper()
	request, _ := http.NewRequest(method, p.url+path, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		request.AddCookie(&http.Cookie{Name: "guard_session", Value: cookie})
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		p.t.Fatal(err)
	}
	defer response.Body.Close()
	var said bytes.Buffer
	said.ReadFrom(response.Body) //nolint:errcheck
	if into != nil {
		if err := json.Unmarshal(said.Bytes(), into); err != nil {
			p.t.Fatalf("%s %s: %v in %s", method, path, err, said.String())
		}
	}
	return response.StatusCode, said.String()
}

func TestInvitingAndWhatEachRoleMayDo(t *testing.T) {
	p := peopled(t)
	ana := p.signedIn("ana@example.com")
	bo := p.signedIn("bo@example.com")

	// Proved by Google, invited by nobody.
	if code, _ := p.as(bo, http.MethodGet, "/api/members", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("somebody not invited = %d, want 401", code)
	}
	if code, said := p.as(ana, http.MethodPost, "/api/members", `{"email":"bo@example.com","role":"admin"}`, nil); code != http.StatusOK {
		t.Fatalf("invite = %d %s", code, said)
	}
	// Being refused ended that session, so arriving is signing in again.
	p.signedIn(bo)

	var roster apimembers.Roster
	if code, said := p.as(bo, http.MethodGet, "/api/members", "", &roster); code != http.StatusOK {
		t.Fatalf("an invited admin reads the list = %d %s", code, said)
	}
	if !roster.SuperAdmin || roster.LoginURL != "https://guard.example.com/login" || len(roster.Members) != 2 {
		t.Fatalf("roster = %#v", roster)
	}
	// The super admin is no row, and is still somebody with a name and a date.
	first := roster.Members[0]
	if first.Email != "ana@example.com" || first.Role != model.RoleSuperAdmin || first.Name == "" || first.Picture == "" || first.LastSeen == nil {
		t.Fatalf("super admin = %#v", first)
	}
	if roster.You.Role != model.RoleAdmin {
		t.Fatalf("you = %#v", roster.You)
	}

	// An admin invites, and touches neither the super admin nor themselves.
	if code, _ := p.as(bo, http.MethodPost, "/api/members", `{"email":"cy@example.com"}`, nil); code != http.StatusOK {
		t.Fatalf("an admin invites = %d", code)
	}
	for what, try := range map[string][3]string{
		"remove the super admin":    {http.MethodDelete, "/api/members/ana@example.com", ""},
		"demote the super admin":    {http.MethodPost, "/api/members", `{"email":"ana@example.com","role":"member"}`},
		"make another super admin":  {http.MethodPost, "/api/members", `{"email":"cy@example.com","role":"super_admin"}`},
		"remove themselves":         {http.MethodDelete, "/api/members/bo@example.com", ""},
		"change their own role":     {http.MethodPost, "/api/members", `{"email":"bo@example.com","role":"member"}`},
		"invite the wrong spelling": {http.MethodPost, "/api/members", `{"email":"cy"}`},
	} {
		if code, said := p.as(bo, try[0], try[1], try[2], nil); code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", what, code, said)
		}
	}

	// A member reads the dashboard and not the guest list.
	cy := p.signedIn("cy@example.com")
	if code, _ := p.as(cy, http.MethodGet, "/api/members", "", nil); code != http.StatusForbidden {
		t.Fatalf("a member reads the list = %d, want 403", code)
	}
	// And an invitation withdrawn is a door shut.
	if code, _ := p.as(bo, http.MethodDelete, "/api/members/cy@example.com", "", nil); code != http.StatusOK {
		t.Fatal("an admin could not remove somebody they invited")
	}
	if code, _ := p.as(cy, http.MethodGet, "/api/summary", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("after being removed = %d, want 401", code)
	}
}

// "One, and nobody can remove them" with a text box beside it is not a rule.
func TestOnlyTheSuperAdminNamesTheSuperAdmin(t *testing.T) {
	p := peopled(t)
	if _, err := p.store.SaveMember(model.Member{Email: "bo@example.com", Role: model.RoleAdmin}); err != nil {
		t.Fatal(err)
	}
	ana, bo := p.signedIn("ana@example.com"), p.signedIn("bo@example.com")
	locked := func(state config.State) string {
		for _, group := range state.Groups {
			for _, value := range group.Values {
				if value.Name == "GUARD_ADMIN_EMAIL" {
					return value.Locked
				}
			}
		}
		t.Fatal("the setting is not in the catalogue")
		return ""
	}

	const taking = `{"values":{"GUARD_ADMIN_EMAIL":"bo@example.com"}}`
	if code, said := p.as(bo, http.MethodPut, "/api/config", taking, nil); code != http.StatusForbidden {
		t.Fatalf("an admin making themselves super admin = %d %s, want 403", code, said)
	}
	var state config.State
	p.as(bo, http.MethodGet, "/api/config", "", &state)
	if locked(state) == "" {
		t.Fatal("the row should say why it cannot be changed")
	}
	// Everything else is still an admin's.
	if code, said := p.as(bo, http.MethodPut, "/api/config", `{"values":{"GUARD_AUTH_SESSION_TTL":"24h"}}`, nil); code != http.StatusOK {
		t.Fatalf("an admin changing another setting = %d %s", code, said)
	}
	state = config.State{}
	if code, said := p.as(ana, http.MethodPut, "/api/config", taking, &state); code != http.StatusOK {
		t.Fatalf("the super admin handing it over = %d %s", code, said)
	}
	if locked(state) != "" {
		t.Fatal("the super admin is not locked out of it")
	}
}
