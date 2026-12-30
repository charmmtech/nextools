package access

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/charmmtech/nextools"
)

func signedIn(roles ...string) context.Context {
	ctx := context.WithValue(context.Background(), nextools.ContextKeyUser, person(roles...))
	return context.WithValue(ctx, nextools.ContextKeyToken, "abc")
}

func TestPersonRequire(t *testing.T) {
	asked, status, body := 0, http.StatusOK, `{"permissions":["taxes.read","taxes.manage"]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		if r.Header.Get("Authorization") != "Bearer abc" {
			t.Errorf("sent %q", r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	before := people
	defer func() { people = before }()
	people = &directory{client: server.Client(), url: func() string { return server.URL }, answers: map[string]*answer{}}

	// Never answered: refuse, but not as if the person lacked the permission.
	status = http.StatusBadGateway
	if code := connect.CodeOf(Require(signedIn("Finance"), TaxesManage)); code != connect.CodeUnavailable {
		t.Fatalf("access down: %v", code)
	}
	status = http.StatusOK
	if err := Require(signedIn("Finance"), GatewaysManage, TaxesManage); err != nil {
		t.Fatal(err)
	}
	if code := connect.CodeOf(Require(signedIn("Finance"), GatewaysManage)); code != connect.CodePermissionDenied {
		t.Fatalf("lacks it: %v", code)
	}
	if asked != 2 {
		t.Fatalf("asked %d times, want 2", asked)
	}

	// Root and customers never cost a call.
	if !Can(signedIn("Root"), GatewaysManage) || Can(signedIn("User", "Supplier", "offline_access"), TaxesRead) || asked != 2 {
		t.Fatalf("Root or a customer went wrong, asked %d times", asked)
	}
	service := &nextools.Claims{PreferredUsername: "service-account-wallet"}
	if Can(context.WithValue(signedIn(), nextools.ContextKeyUser, service), TaxesRead) || Can(context.Background(), TaxesRead) {
		t.Fatal("a service account or nobody holds a permission")
	}

	// The last answer survives an outage; a change comes through once it is over.
	stale := func() { people.answers["Finance"].at = time.Now().Add(-time.Hour) }
	stale()
	status = http.StatusBadGateway
	if err := Require(signedIn("Finance"), TaxesManage); err != nil {
		t.Fatalf("lost the last answer: %v", err)
	}
	stale()
	status, body = http.StatusOK, `{}`
	if Can(signedIn("Finance"), TaxesManage) {
		t.Fatal("a permission taken away still works")
	}
	if !Can(WithPermissions(signedIn("Finance"), TaxesManage), TaxesManage) {
		t.Fatal("WithPermissions is ignored")
	}
}

func TestRequireGrant(t *testing.T) {
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"permission_denied","message":"Finance allows more than you may do"}`))
	}))
	defer server.Close()
	before := people
	defer func() { people = before }()
	people = &directory{client: server.Client(), url: func() string { return server.URL }, answers: map[string]*answer{}}

	if err := RequireGrant(signedIn("Campaign Manager"), "Supplier", "User"); err != nil || asked != 0 {
		t.Fatalf("a partner role: %v after %d calls", err, asked)
	}
	if err := RequireGrant(signedIn("Root"), "Finance"); err != nil {
		t.Fatal(err)
	}
	if code := connect.CodeOf(RequireGrant(signedIn("HR"), "Finance")); code != connect.CodePermissionDenied {
		t.Fatalf("got %v", code)
	}
}
