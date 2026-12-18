package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ottermq/jaildeck/internal/common"
	"github.com/ottermq/jaildeck/internal/state"
)

// A restricted token can do only what its grants name, where any other token
// can do the whole plain API (JD-055). Scopes add to the plain API; grants
// take it away. A platform's worker gets a token that reads and runs commands
// in its own jails, so that a leaked token no longer reaches the rest of the
// host.
//
// The grants:
//
//	read                     any GET: the lists, the details, the metrics, the stream
//	exec:<property>=<value>  POST /api/jails/{name}/exec, in a jail whose
//	                         ZFS user property has that value
//	snapshot:<pattern>@<property>=<value>
//	                         PUT and DELETE /api/jails/{name}/snapshots/{snapshot},
//	                         for a snapshot whose name matches the pattern, in a
//	                         jail whose property has that value (JD-057)
//	vm:<property>=<value>    PUT /api/vms/{name} for a guest that carries that
//	                         property, start, stop, restart and DELETE on one
//	                         that does, and its NIC only on a network a
//	                         network grant reaches (JD-064)
//	network:<property>=<value>
//	                         POST /api/networks for a network that carries
//	                         that property, and DELETE on one that does (JD-064)
//
// Everything else is refused with 403, so what a grant does not name is
// never reached, including routes added after the token was made.

const grantRead = "read"

type grantKind int

const (
	kindRead grantKind = iota
	kindExec
	kindSnapshot
	kindVM
	kindNetwork
)

// grant is one parsed grant: read; exec where a property has a value; or
// snapshots whose names match a pattern, where a property has a value.
type grant struct {
	kind     grantKind
	property string
	value    string
	// pattern is a snapshot name, or a prefix when it ends in *.
	pattern string
}

// snapshotPatternRE is a snapshot name's characters, and a * only at the
// end. A pattern of * alone would reach every snapshot, which is what the
// pattern is there to stop: a leaked token destroying the snapshots a
// replication tool or the operator keeps, the ones to restore from.
var snapshotPatternRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*\*?$`)

const grantList = "the grants are read, exec:<property>=<value>, snapshot:<pattern>@<property>=<value>, " +
	"vm:<property>=<value> and network:<property>=<value>"

func parseGrant(text string) (grant, error) {
	text = strings.TrimSpace(text)
	if text == grantRead {
		return grant{kind: kindRead}, nil
	}
	if selector, ok := strings.CutPrefix(text, "exec:"); ok {
		property, value, err := parseSelector(selector)
		if err != nil {
			return grant{}, fmt.Errorf("%q is not a grant: exec takes a user property and its value, as exec:example:role=cluster", text)
		}
		return grant{kind: kindExec, property: property, value: value}, nil
	}
	for prefix, kind := range map[string]grantKind{"vm:": kindVM, "network:": kindNetwork} {
		if selector, ok := strings.CutPrefix(text, prefix); ok {
			property, value, err := parseSelector(selector)
			if err != nil {
				return grant{}, fmt.Errorf("%q is not a grant: %s takes a user property and its value, as %sexample:role=tenant",
					text, strings.TrimSuffix(prefix, ":"), prefix)
			}
			return grant{kind: kind, property: property, value: value}, nil
		}
	}
	if rest, ok := strings.CutPrefix(text, "snapshot:"); ok {
		// A snapshot's name cannot hold an @, so the first one ends the
		// pattern.
		pattern, selector, ok := strings.Cut(rest, "@")
		property, value, err := parseSelector(selector)
		if !ok || err != nil || !snapshotPatternRE.MatchString(pattern) {
			return grant{}, fmt.Errorf("%q is not a grant: snapshot takes a name or a prefix ending in *, then @ and a user property and its value, as snapshot:example-*@example:role=cluster", text)
		}
		return grant{kind: kindSnapshot, property: property, value: value, pattern: pattern}, nil
	}
	return grant{}, fmt.Errorf("%q is not a grant; %s", text, grantList)
}

// parseSelector reads <property>=<value>. A ZFS user property has a colon in
// its name (zfsprops(7)), which is also what keeps it apart from zfs's own
// properties.
func parseSelector(selector string) (string, string, error) {
	property, value, ok := strings.Cut(selector, "=")
	if !ok || !strings.Contains(property, ":") || value == "" ||
		strings.ContainsFunc(selector, func(r rune) bool { return r < ' ' }) {
		return "", "", errors.New("not a selector")
	}
	return property, value, nil
}

// matches answers whether a snapshot grant's pattern covers name.
func (g grant) matches(name string) bool {
	if prefix, ok := strings.CutSuffix(g.pattern, "*"); ok {
		return strings.HasPrefix(name, prefix)
	}
	return name == g.pattern
}

// ParseGrants reads grants as given to `jaildeck token add --allow`, and
// refuses one it does not understand rather than storing a typo.
func ParseGrants(texts []string) ([]string, error) {
	out := []string{}
	for _, text := range texts {
		if _, err := parseGrant(text); err != nil {
			return nil, err
		}
		if text = strings.TrimSpace(text); !slices.Contains(out, text) {
			out = append(out, text)
		}
	}
	return out, nil
}

// Restricted answers whether a token is limited to its grants.
func Restricted(token state.Token) bool { return len(token.Allow) > 0 }

// DescribeGrants is a token's grants in words, for `token list` and the
// refusal.
func DescribeGrants(allow []string) string {
	parts := make([]string, 0, len(allow))
	for _, text := range allow {
		g, err := parseGrant(text)
		switch {
		case err != nil:
			parts = append(parts, text)
		case g.kind == kindRead:
			parts = append(parts, "read")
		case g.kind == kindSnapshot:
			parts = append(parts, "snapshots named "+g.pattern+" in jails with "+g.property+"="+g.value)
		case g.kind == kindVM:
			parts = append(parts, "guests with "+g.property+"="+g.value)
		case g.kind == kindNetwork:
			parts = append(parts, "networks with "+g.property+"="+g.value)
		default:
			parts = append(parts, "exec in jails with "+g.property+"="+g.value)
		}
	}
	return strings.Join(parts, "; ")
}

// Properties reads the ZFS user properties of a jail, a guest or a network by
// its name, for a grant to match against. They are the app's to supply: auth
// knows none of the three.
type Properties func(ctx context.Context, name string) (map[string]string, error)

// Lookups are where each kind of grant reads what it matches against.
type Lookups struct {
	Jail    Properties
	VM      Properties
	Network Properties
}

// Restrict refuses what a restricted token's grants do not name. It goes
// after RequireAuth, on every authenticated route; for a session or a token
// without grants it does nothing.
func (h *AuthHandler) Restrict(lookups Lookups) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := tokenFromContext(r.Context())
			if !ok || !Restricted(token) {
				next.ServeHTTP(w, r)
				return
			}
			ctx, err := allowed(r, token, lookups)
			if err != nil {
				common.HandlerError(w, err)
				return
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// allowed answers whether a restricted token may make the request, and the
// context to make it in: one carrying a confinement when what the grant
// allows depends on the body (JD-064).
func allowed(r *http.Request, token state.Token, lookups Lookups) (context.Context, error) {
	ctx := r.Context()
	grants := make([]grant, 0, len(token.Allow))
	for _, text := range token.Allow {
		g, err := parseGrant(text)
		if err != nil {
			// A grant this build does not read grants nothing.
			continue
		}
		grants = append(grants, g)
	}
	refuse := func(why string) error {
		return common.NewAppError(http.StatusForbidden, fmt.Sprintf(
			"the token %q may only %s; %s", token.Name, DescribeGrants(token.Allow), why))
	}
	of := func(kind grantKind) []grant {
		var out []grant
		for _, g := range grants {
			if g.kind == kind {
				out = append(out, g)
			}
		}
		return out
	}

	if r.Method == http.MethodGet {
		if len(of(kindRead)) > 0 {
			return ctx, nil
		}
		return ctx, refuse("it has no read grant")
	}

	t := readTarget(r)
	var (
		kind      grantKind
		what      string
		lookup    Properties
		thing     string
		candidate []grant
	)
	switch {
	case t.exec():
		kind, what, lookup, thing = kindExec, "exec", lookups.Jail, "jail"
	case t.snapshot():
		kind, what, lookup, thing = kindSnapshot, "snapshot", lookups.Jail, "jail"
	case t.vmEnsure():
		vms := of(kindVM)
		if len(vms) == 0 {
			return ctx, refuse("it has no vm grant")
		}
		c := common.Confinement{Token: token.Name, Labels: labelsOf(vms)}
		c.Switch = switchCheck(c, of(kindNetwork), lookups.Network)
		return common.WithConfinement(ctx, c), nil
	case t.vmAction():
		kind, what, lookup, thing = kindVM, "vm", lookups.VM, "guest"
	case t.networkCreate():
		networks := of(kindNetwork)
		if len(networks) == 0 {
			return ctx, refuse("it has no network grant")
		}
		return common.WithConfinement(ctx, common.Confinement{Token: token.Name, Labels: labelsOf(networks)}), nil
	case t.networkDestroy():
		kind, what, lookup, thing = kindNetwork, "network", lookups.Network, "network"
	default:
		return ctx, refuse(r.Method + " " + r.URL.Path + " is none of them")
	}
	candidate = of(kind)
	if len(candidate) == 0 {
		return ctx, refuse("it has no " + what + " grant")
	}
	if kind == kindSnapshot {
		// The name is checked before the jail is read: it needs nothing
		// from the host.
		candidate = slices.DeleteFunc(candidate, func(g grant) bool { return !g.matches(t.snapshotName) })
		if len(candidate) == 0 {
			return ctx, refuse("the snapshot name " + t.snapshotName + " matches none of its patterns")
		}
	}
	if lookup == nil {
		return ctx, refuse("this Jail Deck cannot read a " + thing + "'s properties")
	}
	props, err := lookup(ctx, t.name)
	if err != nil {
		// Not found is a 404 whoever asks; anything else, refuse rather
		// than act on something whose properties were not read.
		var appErr *common.AppError
		if errors.As(err, &appErr) && appErr.Code == http.StatusNotFound {
			return ctx, err
		}
		return ctx, refuse("the " + thing + "'s properties could not be read: " + err.Error())
	}
	for _, g := range candidate {
		if props[g.property] == g.value {
			return ctx, nil
		}
	}
	return ctx, refuse("the " + thing + " " + t.name + " has no matching property")
}

func labelsOf(grants []grant) []common.Label {
	out := make([]common.Label, 0, len(grants))
	for _, g := range grants {
		out = append(out, common.Label{Property: g.property, Value: g.value})
	}
	return out
}

// switchCheck is what a vm grant allows a guest's NIC to be put on: a tenant
// network one of the token's network grants matches. Anything else -- the
// default network, a switch the operator made, a network that is another
// platform's -- would let a leaked token put a guest where it could reach
// what is there (JD-064).
func switchCheck(c common.Confinement, networks []grant, lookup Properties) func(context.Context, string) error {
	return func(ctx context.Context, name string) error {
		if len(networks) == 0 {
			return c.Refuse("a guest it makes may have no network interface, since it has no network grant")
		}
		if lookup == nil {
			return c.Refuse("this Jail Deck cannot read a network's properties")
		}
		props, err := lookup(ctx, name)
		var appErr *common.AppError
		if errors.As(err, &appErr) && appErr.Code == http.StatusNotFound {
			return c.Refuse("a guest it makes may only be put on a tenant network its network grants reach, and " +
				strconv.Quote(name) + " is not a tenant network")
		}
		if err != nil {
			return c.Refuse("the properties of the network " + strconv.Quote(name) + " could not be read: " + err.Error())
		}
		for _, g := range networks {
			if props[g.property] == g.value {
				return nil
			}
		}
		return c.Refuse("a guest it makes may only be put on a network its network grants reach, and " +
			strconv.Quote(name) + " has no matching property")
	}
}

// target is what a request's path names, read once. A path with escapes in
// it is not read: the router matches the escaped form and this would read
// the unescaped one, and two readings of one path is how a check and the
// handler come to disagree.
type target struct {
	method       string
	parts        []string
	name         string
	snapshotName string
}

func readTarget(r *http.Request) target {
	t := target{method: r.Method}
	if r.URL.RawPath != "" {
		return t
	}
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 3 || parts[0] != "" || parts[1] != "api" || slices.Contains(parts[2:], "") {
		return t
	}
	t.parts = parts[2:]
	if len(t.parts) > 1 {
		t.name = t.parts[1]
	}
	return t
}

func (t target) is(method string, parts ...string) bool {
	if t.method != method || len(t.parts) != len(parts) {
		return false
	}
	for i, p := range parts {
		if p != "*" && p != t.parts[i] {
			return false
		}
	}
	return true
}

// exec is POST /api/jails/{name}/exec.
func (t target) exec() bool { return t.is(http.MethodPost, "jails", "*", "exec") }

// snapshot is a jail-level snapshot create or destroy. A dataset's snapshots
// and a rollback are not among them: rollback rewrites a jail's data, and
// stays a token with the whole API's to do.
func (t *target) snapshot() bool {
	if t.is(http.MethodPut, "jails", "*", "snapshots", "*") || t.is(http.MethodDelete, "jails", "*", "snapshots", "*") {
		t.snapshotName = t.parts[3]
		return true
	}
	return false
}

// vmEnsure is PUT /api/vms/{name}. POST /api/vms is not: a limited token
// creates by the idempotent PUT, whose retry after a timeout is safe.
func (t target) vmEnsure() bool { return t.is(http.MethodPut, "vms", "*") }

// vmAction is a guest's start, stop, restart or destroy. Its labels and its
// snapshots are not: a token that could relabel a guest could widen its own
// grant.
func (t target) vmAction() bool {
	for _, action := range []string{"start", "stop", "restart"} {
		if t.is(http.MethodPost, "vms", "*", action) {
			return true
		}
	}
	return t.is(http.MethodDelete, "vms", "*")
}

// networkCreate is POST /api/networks; the default network's PUT is not
// among the grants at all.
func (t target) networkCreate() bool { return t.is(http.MethodPost, "networks") }

// networkDestroy is DELETE /api/networks/{name}.
func (t target) networkDestroy() bool {
	return t.is(http.MethodDelete, "networks", "*") && t.name != "default"
}
