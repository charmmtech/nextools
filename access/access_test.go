package access

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/charmmtech/nextools"
)

func person(roles ...string) *nextools.Claims {
	c := &nextools.Claims{PreferredUsername: "efua", Name: "Efua"}
	c.RealmAccess.Roles = roles
	return c
}

func checker(source Source) (*Checker, *bytes.Buffer) {
	out := &bytes.Buffer{}
	return New(source, nextools.NewLoggerBuilder().WithService("test").WithNoColor(true).WithOutput(out).Build()), out
}

func fixed(rules Rules) Source {
	return func(context.Context, int64) (Rules, error) { return rules, nil }
}

var sample = Rules{Version: 3, Roles: map[string][]string{
	"Root": {"taxes.write", "charges.read"}, "Finance": {"taxes.write"}, "Support": {"charges.read"},
}}

func TestRequire(t *testing.T) {
	c, _ := checker(fixed(sample))
	if code := connect.CodeOf(c.Require(person("Root"), "taxes.write")); code != connect.CodeUnavailable {
		t.Fatalf("before any rules: %v, want unavailable", code)
	}
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	service := &nextools.Claims{PreferredUsername: "service-account-wallet"}
	service.RealmAccess.Roles = []string{"Root"}
	for name, tc := range map[string]struct {
		claims     *nextools.Claims
		permission string
		want       connect.Code // 0 when allowed
	}{
		"holds it":           {person("User", "Finance"), "taxes.write", 0},
		"holds another":      {person("Support"), "taxes.write", connect.CodePermissionDenied},
		"either role":        {person("Support", "Finance"), "taxes.write", 0},
		"customer":           {person("User"), "taxes.write", connect.CodePermissionDenied},
		"unknown permission": {person("Root"), "taxes.wirte", connect.CodePermissionDenied},
		"service account":    {service, "taxes.write", connect.CodePermissionDenied},
		"not signed in":      {nil, "taxes.write", connect.CodeUnauthenticated},
	} {
		err := c.Require(tc.claims, tc.permission)
		if (err == nil) != (tc.want == 0) || (err != nil && connect.CodeOf(err) != tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

func TestRefreshKeepsTheLastGoodRules(t *testing.T) {
	var next Rules
	var fail error
	var asked int64
	c, _ := checker(func(_ context.Context, known int64) (Rules, error) { asked = known; return next, fail })

	next = Rules{Unchanged: true}
	if c.Refresh(context.Background()) == nil || c.Ready() {
		t.Error("an empty first answer counted as rules")
	}
	next = sample
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	for name, broken := range map[string]func(){
		"unreachable":  func() { fail = errors.New("down") },
		"without Root": func() { fail, next = nil, Rules{Version: 4} },
		"unchanged":    func() { next = Rules{Version: 3, Unchanged: true} },
	} {
		broken()
		_ = c.Refresh(context.Background())
		if asked != 3 {
			t.Errorf("%s: asked with version %d, want 3", name, asked)
		}
		if err := c.Require(person("Finance"), "taxes.write"); err != nil {
			t.Errorf("%s: lost the rules: %v", name, err)
		}
	}
	fail, next = nil, Rules{Version: 5, Roles: map[string][]string{"Root": {"taxes.write"}, "Finance": nil}}
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.Require(person("Finance"), "taxes.write") == nil {
		t.Error("a permission taken away still works")
	}
}

func TestCompareLogsEachDisagreementOnce(t *testing.T) {
	c, out := checker(fixed(sample))
	refused := errors.New("no")
	count := func() int { return strings.Count(out.String(), "disagree") }

	c.Compare(person("Finance"), "/Tax/Set", "taxes.write", refused) // no rules yet
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.Compare(person("Finance"), "/Tax/Set", "taxes.write", nil)
	c.Compare(person("Support"), "/Tax/Set", "taxes.write", refused)
	c.Compare(&nextools.Claims{PreferredUsername: "service-account-wallet"}, "/Tax/Set", "taxes.write", nil)
	c.Compare(nil, "/Tax/Set", "taxes.write", refused)
	if count() != 0 {
		t.Fatalf("logged an agreement: %s", out)
	}
	for range 3 {
		c.Compare(person("Finance"), "/Tax/Set", "taxes.write", refused)
		c.Compare(person("Support"), "/Tax/Set", "taxes.write", nil)
	}
	if count() != 2 {
		t.Errorf("logged %d disagreements, want 2: %s", count(), out)
	}
}

func TestFromService(t *testing.T) {
	status, answer := http.StatusOK, `{"version":"12","roles":[{"name":"Root","permissions":["taxes.write"]},{"name":"Empty"}]}`
	var sent map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != getRulesPath || r.Header.Get("Authorization") != "Bearer abc" {
			t.Errorf("called %s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer server.Close()
	source := FromService(server.URL+"/", func(context.Context) (string, error) { return "abc", nil }, nil)

	rules, err := source(context.Background(), 7)
	if err != nil || rules.Version != 12 || len(rules.Roles) != 2 || rules.Roles["Root"][0] != "taxes.write" || sent["knownVersion"] != "7" {
		t.Errorf("got %+v, %v after sending %v", rules, err, sent)
	}
	status, answer = http.StatusForbidden, `{"code":"permission_denied","message":"only our own services can call this"}`
	if _, err := source(context.Background(), 7); err == nil || !strings.Contains(err.Error(), "only our own services") {
		t.Errorf("a refusal gave %v", err)
	}
	noToken := FromService(server.URL, func(context.Context) (string, error) { return "", errors.New("no secret") }, nil)
	if _, err := noToken(context.Background(), 0); err == nil {
		t.Error("carried on without a token")
	}
}
