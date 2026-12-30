package access

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/charmmtech/nextools"
)

// This file answers "may the person making this call do that?" for a service's handlers:
//
//	if err := access.Require(ctx, access.TaxesManage); err != nil {
//		return nil, err
//	}
//
// It works anywhere after the token interceptor and needs no set-up. It asks the access service with
// the person's own token, and shares each answer between everyone with the same roles for a while.
//
// Permissions say what someone may do, not where. Which country or region they work in comes from
// their account, and the service checks that itself.

const (
	freshFor    = 30 * time.Second
	askTimeout  = 3 * time.Second
	maxRoleSets = 1000

	myPermissionsPath = "/charmmtech.access.v1.AccessService/GetMyPermissions"
	checkGrantPath    = "/charmmtech.access.v1.AccessService/CheckGrant"
)

type (
	heldKey   struct{}
	grantsKey struct{}
)

// WithPermissions fixes what the person in ctx holds, for tests.
func WithPermissions(ctx context.Context, permissions ...string) context.Context {
	return context.WithValue(ctx, heldKey{}, permissions)
}

// WithGrants fixes which staff roles the person in ctx may give out, for tests.
func WithGrants(ctx context.Context, roles ...string) context.Context {
	return context.WithValue(ctx, grantsKey{}, roles)
}

// Require returns nil if the signed-in person holds any one of the permissions, or the error to
// return. Root holds them all. Service accounts hold none: decide about them first.
func Require(ctx context.Context, permissions ...string) error {
	claims, _ := ctx.Value(nextools.ContextKeyUser).(*nextools.Claims)
	if claims == nil {
		return connect.NewError(connect.CodeUnauthenticated, errors.New("not signed in"))
	}
	if claims.IsClientToken() {
		return connect.NewError(connect.CodePermissionDenied, errors.New("service accounts hold no permissions"))
	}
	if claims.HasRole("Root") {
		return nil
	}
	held, fixed := ctx.Value(heldKey{}).([]string)
	if !fixed && claims.IsStaff() {
		var err error
		if held, err = people.permissionsOf(ctx, claims); err != nil {
			return connect.NewError(connect.CodeUnavailable, fmt.Errorf("your permissions can't be checked right now, try again shortly: %w", err))
		}
	}
	if slices.ContainsFunc(permissions, func(p string) bool { return slices.Contains(held, p) }) {
		return nil
	}
	return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("this needs the %s permission", strings.Join(permissions, " or ")))
}

// Can is Require as a yes or no. It is no while the access service has never answered.
func Can(ctx context.Context, permissions ...string) bool { return Require(ctx, permissions...) == nil }

// RequireGrant returns nil if the person may give these staff roles to someone, or look after an
// account that holds them. Nobody hands out more than they hold themselves.
func RequireGrant(ctx context.Context, roles ...string) error {
	claims, _ := ctx.Value(nextools.ContextKeyUser).(*nextools.Claims)
	if claims == nil {
		return connect.NewError(connect.CodeUnauthenticated, errors.New("not signed in"))
	}
	roles = slices.DeleteFunc(slices.Clone(roles), func(role string) bool { return !nextools.IsStaffRole(role) })
	if len(roles) == 0 || claims.HasRole("Root") || claims.IsClientToken() {
		return nil
	}
	if fixed, ok := ctx.Value(grantsKey{}).([]string); ok {
		for _, role := range roles {
			if !slices.Contains(fixed, role) {
				return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("you can't give out the %s role", role))
			}
		}
		return nil
	}
	return people.ask(ctx, checkGrantPath, map[string]any{"roles": roles}, nil)
}

type answer struct {
	mu          sync.Mutex // one question at a time per set of roles
	at          time.Time
	known       bool
	permissions []string
}

type directory struct {
	client *http.Client
	url    func() string

	mu      sync.Mutex
	answers map[string]*answer
}

var people = &directory{client: http.DefaultClient, url: ServiceURL, answers: map[string]*answer{}}

// ServiceURL is where the access service is: ACCESS.URL, or its address on the shared network.
func ServiceURL() string {
	if url := os.Getenv("ACCESS.URL"); url != "" {
		return url
	}
	// The access container's address on the shared Docker network.
	return "http://access:8080"
}

func (d *directory) permissionsOf(ctx context.Context, claims *nextools.Claims) ([]string, error) {
	roles := slices.Clone(claims.RealmAccess.Roles)
	slices.Sort(roles)
	key := strings.Join(roles, "|")
	d.mu.Lock()
	if len(d.answers) >= maxRoleSets {
		clear(d.answers)
	}
	a := d.answers[key]
	if a == nil {
		a = &answer{}
		d.answers[key] = a
	}
	d.mu.Unlock()

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.known && time.Since(a.at) < freshFor {
		return a.permissions, nil
	}
	var reply struct {
		Permissions []string `json:"permissions"`
	}
	if err := d.ask(ctx, myPermissionsPath, struct{}{}, &reply); err != nil {
		if a.known {
			// The last answer stays in use while the access service is away. Wait before asking again,
			// so that every call doesn't have to sit through the timeout.
			a.at = time.Now()
			return a.permissions, nil
		}
		return nil, err
	}
	a.at, a.known, a.permissions = time.Now(), true, reply.Permissions
	return a.permissions, nil
}

// ask calls the access service as the signed-in person, in the Connect protocol's JSON form.
func (d *directory) ask(ctx context.Context, path string, question, reply any) error {
	token, _ := ctx.Value(nextools.ContextKeyToken).(string)
	if token == "" {
		return connect.NewError(connect.CodeUnavailable, errors.New("the caller's token isn't in the context"))
	}
	body, err := json.Marshal(question)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(d.url(), "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	res, err := d.client.Do(req)
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, errors.New("the access service can't be reached"))
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxRulesAnswer))
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, err)
	}
	if res.StatusCode != http.StatusOK {
		var refusal struct{ Code, Message string }
		_ = json.Unmarshal(raw, &refusal)
		if refusal.Code == connect.CodePermissionDenied.String() {
			return connect.NewError(connect.CodePermissionDenied, errors.New(refusal.Message))
		}
		return connect.NewError(connect.CodeUnavailable, fmt.Errorf("the access service answered HTTP %d %s", res.StatusCode, refusal.Message))
	}
	if reply == nil {
		return nil
	}
	return json.Unmarshal(raw, reply)
}
