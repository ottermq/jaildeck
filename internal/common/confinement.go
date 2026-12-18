package common

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// A Confinement is what a limited token's grant asks of a thing it creates,
// when the grant cannot be checked from the path alone (JD-064): a guest or a
// network made by PUT /api/vms/{name} or POST /api/networks must carry one of
// the grant's labels, and a guest may only be put on a network another of the
// token's grants reaches.
//
// The grant check goes before the handler and sees only the path. The body is
// read once, by the handler, and the service holds it against the
// confinement the check left in the context, before anything runs: one
// reading of the request, so a check and the handler cannot come to disagree
// about what it says.
type Confinement struct {
	// Token is the limited token's name, for the refusal.
	Token string
	// Labels are the grant's selectors: what is made must carry one of
	// them, property and value both.
	Labels []Label
	// Switch, when not nil, says whether a guest may be put on the named
	// vm-bhyve switch. A guest with no NIC needs no answer.
	Switch func(ctx context.Context, name string) error
}

// Label is one ZFS user property and its value.
type Label struct {
	Property string
	Value    string
}

func (l Label) String() string { return l.Property + "=" + l.Value }

type confinementKey struct{}

// WithConfinement is ctx carrying c.
func WithConfinement(ctx context.Context, c Confinement) context.Context {
	return context.WithValue(ctx, confinementKey{}, c)
}

// ConfinementOf is the confinement a limited token's grant left, and whether
// there is one: none for a session or a token with the whole API.
func ConfinementOf(ctx context.Context) (Confinement, bool) {
	c, ok := ctx.Value(confinementKey{}).(Confinement)
	return c, ok
}

// Admit refuses properties that carry none of the confinement's labels, with
// what is a 403 to the client: the request is well formed, and the token may
// not make it. what is "a guest" or "a network". Other properties alongside
// are the client's own business (JD-011).
func (c Confinement) Admit(what string, properties map[string]string) error {
	for _, l := range c.Labels {
		if v, ok := properties[l.Property]; ok && v == l.Value {
			return nil
		}
	}
	return c.Refuse(fmt.Sprintf("%s it makes must carry %s in its properties", what, c.labels()))
}

// Holds says whether properties, read off something that is already there,
// carry one of the confinement's labels.
func (c Confinement) Holds(properties map[string]string) bool {
	for _, l := range c.Labels {
		if properties[l.Property] == l.Value {
			return true
		}
	}
	return false
}

// Refuse is a 403 in the confinement's words.
func (c Confinement) Refuse(why string) error {
	return NewAppError(http.StatusForbidden, fmt.Sprintf("the token %q is limited to its grants; %s", c.Token, why))
}

func (c Confinement) labels() string {
	parts := make([]string, 0, len(c.Labels))
	for _, l := range c.Labels {
		parts = append(parts, l.String())
	}
	sort.Strings(parts)
	if len(parts) == 1 {
		return parts[0]
	}
	return "one of " + strings.Join(parts, ", ")
}
