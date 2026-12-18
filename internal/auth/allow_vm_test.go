package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ottermq/jaildeck/internal/common"
	"github.com/ottermq/jaildeck/internal/state"
)

func TestVMAndNetworkGrantsParse(t *testing.T) {
	got, err := ParseGrants([]string{"vm:example:role=tenant-vm", "network:example:role=tenant"})
	if err != nil || strings.Join(got, ",") != "vm:example:role=tenant-vm,network:example:role=tenant" {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{"vm", "vm:", "vm:role=tenant", "vm:example:role=", "network:example:role",
		"network:example:role=a\nb", "vms:example:role=x"} {
		if _, err := ParseGrants([]string{bad}); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	if d := DescribeGrants([]string{"vm:example:role=tenant-vm", "network:example:role=tenant"}); d !=
		"guests with example:role=tenant-vm; networks with example:role=tenant" {
		t.Errorf("described as %q", d)
	}
}

var platform = state.Token{Name: "worker", Scopes: []string{},
	Allow: []string{"read", "vm:example:role=tenant-vm", "network:example:role=tenant"}}

func asToken(token state.Token) context.Context {
	return context.WithValue(context.Background(), bearerKey{}, token)
}

func TestTheVMAndNetworkGrantsReachOnlyWhatTheyName(t *testing.T) {
	ctx := asToken(platform)
	for _, c := range []struct {
		name, method, target string
		want                 int
		mentions             string
	}{
		{"ensure a guest", "PUT", "/api/vms/tenant-2", 204, ""},
		{"start its guest", "POST", "/api/vms/tenant-1/start", 204, ""},
		{"stop its guest", "POST", "/api/vms/tenant-1/stop", 204, ""},
		{"restart its guest", "POST", "/api/vms/tenant-1/restart", 204, ""},
		{"destroy its guest", "DELETE", "/api/vms/tenant-1?confirm=tenant-1", 204, ""},
		{"start another guest", "POST", "/api/vms/plain/start", 403, "has no matching property"},
		{"destroy another guest", "DELETE", "/api/vms/plain", 403, "has no matching property"},
		{"a guest that is not there", "POST", "/api/vms/nope/start", 404, "no guest named nope"},
		{"a guest whose labels cannot be read", "POST", "/api/vms/broken/stop", 403, "could not be read"},
		{"relabel its guest", "PATCH", "/api/vms/tenant-1/properties", 403, "is none of them"},
		{"snapshot its guest", "PUT", "/api/vms/tenant-1/snapshots/s1", 403, "is none of them"},
		{"the non-idempotent create", "POST", "/api/vms", 403, "is none of them"},
		{"an escaped guest name", "POST", "/api/vms/tenant%2D1/start", 403, "is none of them"},
		{"create a network", "POST", "/api/networks", 204, ""},
		{"destroy its network", "DELETE", "/api/networks/acme?confirm=acme", 204, ""},
		{"destroy another network", "DELETE", "/api/networks/other", 403, "has no matching property"},
		{"the default network", "PUT", "/api/networks/default", 403, "is none of them"},
		{"delete the default network", "DELETE", "/api/networks/default", 403, "is none of them"},
		{"exec in a jail", "POST", "/api/jails/web/exec", 403, "no exec grant"},
		{"a jail's snapshot", "PUT", "/api/jails/web/snapshots/example-x", 403, "no snapshot grant"},
		{"the firewall", "POST", "/api/firewall/reload", 403, "is none of them"},
		{"an image", "POST", "/api/images", 403, "is none of them"},
		{"a read", "GET", "/api/vms", 204, ""},
	} {
		code, body := restrict(t, ctx, c.method, c.target)
		if code != c.want || !strings.Contains(body, c.mentions) {
			t.Errorf("%s: %d %s, want %d mentioning %q", c.name, code, body, c.want, c.mentions)
		}
	}
	// Without the grants, none of it.
	reader := asToken(state.Token{Name: "reader", Scopes: []string{}, Allow: []string{"read"}})
	for _, c := range [][2]string{{"PUT", "/api/vms/tenant-2"}, {"POST", "/api/vms/tenant-1/start"},
		{"POST", "/api/networks"}, {"DELETE", "/api/networks/acme"}} {
		if code, body := restrict(t, reader, c[0], c[1]); code != 403 || !strings.Contains(body, "has no") {
			t.Errorf("%s %s with read alone: %d %s", c[0], c[1], code, body)
		}
	}
}

// confinementFor runs one request through Restrict and answers the
// confinement the handler was given.
func confinementFor(t *testing.T, token state.Token, method, target string) (common.Confinement, bool) {
	t.Helper()
	var got common.Confinement
	var ok bool
	h := NewAuthHandler(nil)
	handler := h.Restrict(Lookups{VM: guestLabels, Network: networkLabels})(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) { got, ok = common.ConfinementOf(r.Context()) }))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(method, target, nil).WithContext(asToken(token)))
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s: %d %s", method, target, rec.Code, rec.Body.String())
	}
	return got, ok
}

func TestAGuestIsConfinedToItsLabelAndItsTokensNetworks(t *testing.T) {
	c, ok := confinementFor(t, platform, "PUT", "/api/vms/tenant-2")
	if !ok {
		t.Fatal("no confinement")
	}
	if err := c.Admit("a guest", map[string]string{"example:role": "tenant-vm", "example:instance": "2"}); err != nil {
		t.Errorf("its own label with another beside it: %v", err)
	}
	for _, props := range []map[string]string{nil, {"example:role": "cluster"}, {"other:role": "tenant-vm"}} {
		if err := c.Admit("a guest", props); !isForbidden(err) || !strings.Contains(err.Error(), "example:role=tenant-vm") {
			t.Errorf("%v admitted: %v", props, err)
		}
	}
	ctx := context.Background()
	if err := c.Switch(ctx, "acme"); err != nil {
		t.Errorf("its own network: %v", err)
	}
	for sw, why := range map[string]string{"other": "no matching property", "default": "not a tenant network",
		"public": "not a tenant network"} {
		if err := c.Switch(ctx, sw); !isForbidden(err) || !strings.Contains(err.Error(), why) {
			t.Errorf("switch %s: %v", sw, err)
		}
	}
	// A vm grant with no network grant makes guests with no NIC.
	alone := state.Token{Name: "worker", Scopes: []string{}, Allow: []string{"vm:example:role=tenant-vm"}}
	c, _ = confinementFor(t, alone, "PUT", "/api/vms/tenant-2")
	if err := c.Switch(ctx, "acme"); !isForbidden(err) || !strings.Contains(err.Error(), "no network grant") {
		t.Errorf("switch with no network grant: %v", err)
	}
	// A network is confined to the network grant's label, and has no switch.
	c, ok = confinementFor(t, platform, "POST", "/api/networks")
	if !ok || c.Switch != nil || c.Admit("a network", map[string]string{"example:role": "tenant"}) != nil ||
		!isForbidden(c.Admit("a network", map[string]string{"example:role": "tenant-vm"})) {
		t.Errorf("network confinement = %+v", c)
	}
	// A session or a whole-API token is confined by nothing.
	if _, ok := confinementFor(t, state.Token{Name: "admin", Scopes: []string{}}, "PUT", "/api/vms/x"); ok {
		t.Error("a whole-API token was confined")
	}
}

func isForbidden(err error) bool {
	appErr, ok := err.(*common.AppError)
	return ok && appErr.Code == http.StatusForbidden
}
