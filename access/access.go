// Package access answers "do any of this person's roles hold this permission?" from the rules the
// access service owns, kept in memory.
//
// It is adopted in two steps. First a service keeps its own role checks and calls Compare next to
// them, which only logs where the two disagree. Once the log is quiet, it switches to Require.
//
// Only staff permissions live here. Which country a record belongs to, whose record it is, and
// whether a partner is approved are still checked by the service itself.
package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/charmmtech/nextools"
)

// Rules is what every role allows, at one version.
type Rules struct {
	Version int64
	// Unchanged is set when the caller already has this version. Roles is then empty.
	Unchanged bool
	Roles     map[string][]string
}

// Source fetches the rules, given the version already held (0 for none).
type Source func(ctx context.Context, knownVersion int64) (Rules, error)

const (
	defaultInterval = time.Minute
	fetchTimeout    = 10 * time.Second
)

// Checker holds the latest rules. It is safe for concurrent use.
type Checker struct {
	source   Source
	logger   nextools.LoggerClient
	interval time.Duration

	refreshing sync.Mutex // one fetch at a time

	mu       sync.RWMutex
	loaded   bool
	version  int64
	roles    map[string]map[string]bool
	reported map[string]bool // disagreements already logged for this version
}

type Option func(*Checker)

// WithInterval changes how often Run asks for new rules. The default is a minute.
func WithInterval(interval time.Duration) Option {
	return func(c *Checker) {
		if interval > 0 {
			c.interval = interval
		}
	}
}

// New returns a Checker with no rules yet: call Run, or Refresh, to load them.
func New(source Source, logger nextools.LoggerClient, opts ...Option) *Checker {
	c := &Checker{source: source, logger: logger, interval: defaultInterval, reported: map[string]bool{}}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Run loads the rules and keeps them fresh until ctx ends. Start it in its own goroutine. When the
// access service can't be reached the last rules stay in use.
func (c *Checker) Run(ctx context.Context) {
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	failing := false
	for {
		err := c.Refresh(ctx)
		if ctx.Err() != nil {
			return
		}
		// Say it once when it starts failing and once when it recovers, not every minute.
		if err != nil && !failing {
			c.logger.Warn("could not refresh access rules", nextools.F("have_rules", c.Ready()), nextools.Err(err))
		} else if err == nil && failing {
			c.logger.Info("access rules are refreshing again")
		}
		failing = err != nil

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Refresh fetches the rules now. Call it on access.role.> events so a change applies at once.
func (c *Checker) Refresh(ctx context.Context) error {
	c.refreshing.Lock()
	defer c.refreshing.Unlock()

	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	c.mu.RLock()
	known := c.version
	c.mu.RUnlock()

	rules, err := c.source(ctx, known)
	if err != nil {
		return err
	}
	if rules.Unchanged {
		if !c.Ready() {
			return errors.New("the access service sent no rules")
		}
		return nil
	}
	// Root always holds everything, so an answer without it is broken. Keep what we have.
	if len(rules.Roles["Root"]) == 0 {
		return errors.New("the access service sent rules without Root")
	}

	roles := make(map[string]map[string]bool, len(rules.Roles))
	for role, permissions := range rules.Roles {
		held := make(map[string]bool, len(permissions))
		for _, permission := range permissions {
			held[permission] = true
		}
		roles[role] = held
	}
	c.mu.Lock()
	c.loaded, c.version, c.roles, c.reported = true, rules.Version, roles, map[string]bool{}
	c.mu.Unlock()
	return nil
}

// Ready reports whether any rules have been loaded.
func (c *Checker) Ready() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.loaded
}

// Require returns nil if one of the person's roles holds the permission, or the error to return. It
// refuses while there are no rules. Service accounts hold no permissions: decide about them first.
func (c *Checker) Require(claims *nextools.Claims, permission string) error {
	if claims == nil {
		return connect.NewError(connect.CodeUnauthenticated, errors.New("not signed in"))
	}
	if claims.IsClientToken() {
		return connect.NewError(connect.CodePermissionDenied, errors.New("service accounts hold no permissions"))
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.loaded {
		return connect.NewError(connect.CodeUnavailable, errors.New("access rules aren't loaded yet, try again shortly"))
	}
	if !c.holds(claims, permission) {
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("this needs the %s permission", permission))
	}
	return nil
}

// Compare logs when the rules and the service's own role check disagree about a person. own is that
// check's answer: nil when it allowed the call. Compare never changes what happens.
//
// Use it only where the RPC is for staff alone. On one that customers may also call, the service's
// check allows people the rules know nothing about.
func (c *Checker) Compare(claims *nextools.Claims, procedure, permission string, own error) {
	if claims == nil || claims.IsClientToken() {
		return
	}
	c.mu.RLock()
	loaded, version, held := c.loaded, c.version, c.holds(claims, permission)
	c.mu.RUnlock()
	if !loaded || held == (own == nil) {
		return
	}

	roles := slices.Clone(claims.RealmAccess.Roles)
	slices.Sort(roles)
	key := strings.Join(append([]string{procedure, permission, fmt.Sprint(held)}, roles...), "|")
	c.mu.Lock()
	seen := c.reported[key]
	if c.version == version {
		c.reported[key] = true
	}
	c.mu.Unlock()
	if seen {
		return
	}
	c.logger.Warn("access rules disagree with this service's own check",
		nextools.F("procedure", procedure), nextools.F("permission", permission), nextools.F("roles", roles),
		nextools.F("service_allows", own == nil), nextools.F("rules_allow", held), nextools.F("rules_version", version))
}

// holds needs c.mu.
func (c *Checker) holds(claims *nextools.Claims, permission string) bool {
	return slices.ContainsFunc(claims.RealmAccess.Roles, func(role string) bool { return c.roles[role][permission] })
}
