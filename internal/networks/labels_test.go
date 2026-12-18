package networks

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/ottermq/jaildeck/internal/common"
)

var acmeLabels = map[string]string{"example:role": "tenant", "example:account": "0f8e2c1a-7d3b-4c55-9e1f-2a6b8c0d4e71"}

func TestANetworksLabelsAreKeptInItsBridgesDescription(t *testing.T) {
	h := readyHost()
	s, _ := service(h)
	ctx := context.Background()
	n, err := s.CreateNetwork(ctx, CreateNetworkRequest{Name: "acme", Tenant: "acme", Properties: acmeLabels})
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(n.Properties, acmeLabels) {
		t.Errorf("made with %v", n.Properties)
	}
	want := "jaildeck:network=acme;tenant=acme;example:account=0f8e2c1a-7d3b-4c55-9e1f-2a6b8c0d4e71;example:role=tenant"
	if b := h.bridges["jdn0"]; b == nil || b.Description != want {
		t.Errorf("bridge = %+v\nwant description %s", b, want)
	}
	read, err := s.Network(ctx, "acme")
	if err != nil || !maps.Equal(read.Properties, acmeLabels) || read.Tenant != "acme" {
		t.Errorf("read back as %+v, %v", read, err)
	}
	// One without any answers an empty object, not null.
	if _, err := s.CreateNetwork(ctx, CreateNetworkRequest{Name: "globex"}); err != nil {
		t.Fatal(err)
	}
	if read, _ := s.Network(ctx, "globex"); read.Properties == nil || len(read.Properties) != 0 {
		t.Errorf("globex = %+v", read)
	}

	// A reboot takes the bridges; restore puts the labels back with them.
	h.reboot()
	list, _ := s.Networks(ctx)
	if len(list.Missing) != 2 || !maps.Equal(list.Missing[0].Properties, acmeLabels) {
		t.Errorf("missing = %+v", list.Missing)
	}
	if _, err := s.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if b := h.bridges["jdn0"]; b == nil || b.Description != want {
		t.Errorf("restored bridge = %+v", b)
	}
	if done, err := s.Restore(ctx); err != nil || len(done.Created) != 0 {
		t.Errorf("second restore: %+v, %v", done, err)
	}
}

func TestADescriptionFromAnEarlierJailDeckStillReads(t *testing.T) {
	name, tenant, properties, ok := parseDescription("jaildeck:network=acme;tenant=acme")
	if !ok || name != "acme" || tenant != "acme" || len(properties) != 0 {
		t.Errorf("read %q %q %v %v", name, tenant, properties, ok)
	}
	// A field it does not know is passed over.
	name, _, properties, ok = parseDescription("jaildeck:network=acme;later=thing;example:role=tenant")
	if !ok || name != "acme" || !maps.Equal(properties, map[string]string{"example:role": "tenant"}) {
		t.Errorf("read %q %v %v", name, properties, ok)
	}
}

func TestANetworksLabelsAreCheckedBeforeAnythingRuns(t *testing.T) {
	h := readyHost()
	s, rec := service(h)
	long := strings.Repeat("a", 129)
	nine := map[string]string{}
	for i := range 9 {
		nine["example:p"+string(rune('a'+i))] = "x"
	}
	for _, props := range []map[string]string{
		{"role": "tenant"},
		{"Example:role": "tenant"},
		{"example:role": "two words"},
		{"example:role": "a;b"},
		{"example:role": "a=b"},
		{"example:role": ""},
		{"example:role": long},
		nine,
	} {
		_, err := s.CreateNetwork(context.Background(), CreateNetworkRequest{Name: "acme", Properties: props})
		var appErr *common.AppError
		if !asAppError(err, &appErr) || appErr.Code != http.StatusBadRequest {
			t.Errorf("%v: %v", props, err)
		}
	}
	if len(rec.entries) != 0 {
		t.Errorf("ran %v", rec.ops())
	}
}

func TestAConfinedCreateMakesOnlyALabelledNetwork(t *testing.T) {
	h := readyHost()
	s, rec := service(h)
	ctx := common.WithConfinement(context.Background(), common.Confinement{Token: "worker",
		Labels: []common.Label{{Property: "example:role", Value: "tenant"}}})
	for _, props := range []map[string]string{nil, {"example:role": "tenant-vm"}, {"example:account": "x"}} {
		_, err := s.CreateNetwork(ctx, CreateNetworkRequest{Name: "acme", Properties: props})
		var appErr *common.AppError
		if !asAppError(err, &appErr) || appErr.Code != http.StatusForbidden {
			t.Errorf("%v: %v", props, err)
		}
	}
	if len(rec.entries) != 0 {
		t.Fatalf("ran %v", rec.ops())
	}
	if _, err := s.CreateNetwork(ctx, CreateNetworkRequest{Name: "acme", Tenant: "acme", Properties: acmeLabels}); err != nil {
		t.Errorf("its own label: %v", err)
	}
}

func asAppError(err error, target **common.AppError) bool {
	e, ok := err.(*common.AppError)
	*target = e
	return ok
}
