package vms

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ottermq/jaildeck/internal/common"
)

// keptProperties keeps what is set on each dataset, so a guest's labels read
// back as they were written, and can be told to fail the write.
type keptProperties struct {
	on   map[string]map[string]string
	fail error
}

func (p *keptProperties) UserPropertiesOf(_ context.Context, datasets []string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	for _, d := range datasets {
		if labels, ok := p.on[d]; ok {
			out[d] = maps.Clone(labels)
		}
	}
	return out, nil
}

func (p *keptProperties) SetUserProperties(_ context.Context, dataset string, properties map[string]*string) (map[string]string, error) {
	if p.fail != nil {
		return nil, p.fail
	}
	if p.on[dataset] == nil {
		p.on[dataset] = map[string]string{}
	}
	for k, v := range properties {
		p.on[dataset][k] = *v
	}
	return maps.Clone(p.on[dataset]), nil
}

func labelledMaker() (*maker, *keptProperties, *Service) {
	m := newMaker()
	p := &keptProperties{on: map[string]map[string]string{}}
	s, _ := newMakerService(m)
	s.SetProperties(p)
	return m, p, s
}

var tenantLabels = map[string]string{"example:role": "tenant-vm", "example:instance": "7"}

func TestAGuestIsLabelledRightAfterItIsMade(t *testing.T) {
	m, p, s := labelledMaker()
	req := made
	req.Properties = tenantLabels
	if _, err := s.Create(context.Background(), req); err == nil {
		t.Fatal("made a guest with no name")
	}
	req.Name = "tenant-7"
	created, err := s.Create(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(p.on["tank/vm/tenant-7"], tenantLabels) {
		t.Errorf("labels = %v", p.on["tank/vm/tenant-7"])
	}
	// Before the NIC, the disk and the start.
	if !slices.Equal(m.calls[:2], []string{"create", "private"}) || slices.Index(m.calls, "network") < 0 {
		t.Errorf("calls = %v", m.calls)
	}
	if created.Name != "tenant-7" || !maps.Equal(created.Properties, tenantLabels) {
		t.Errorf("created = %+v", created)
	}
}

func TestALabelThatCannotBeSetDestroysTheGuest(t *testing.T) {
	m, p, s := labelledMaker()
	p.fail = errors.New("zfs: permission denied")
	req := made
	req.Name, req.Properties = "tenant-7", tenantLabels
	_, err := s.Create(context.Background(), req)
	wantAppError(t, err, http.StatusInternalServerError, "could not set its properties")
	if !slices.Contains(m.calls, "destroy") || slices.Contains(m.calls, "network") {
		t.Errorf("calls = %v", m.calls)
	}
}

func TestAGuestsLabelsAreCheckedBeforeAnythingRuns(t *testing.T) {
	m, _, s := labelledMaker()
	for _, props := range []map[string]string{{"role": "x"}, {"example:role=x": "y"}, {"example: role": "x"}} {
		req := made
		req.Name, req.Properties = "tenant-7", props
		_, err := s.Create(context.Background(), req)
		wantAppError(t, err, http.StatusBadRequest, "is not a user property")
	}
	if len(m.calls) != 0 {
		t.Errorf("ran %v", m.calls)
	}
	// Without the storage access to keep them, before anything runs too.
	s.SetProperties(nil)
	req := made
	req.Name, req.Properties = "tenant-7", tenantLabels
	_, err := s.Create(context.Background(), req)
	wantAppError(t, err, http.StatusNotImplemented, "label a guest")
	if len(m.calls) != 0 {
		t.Errorf("ran %v", m.calls)
	}
}

// confined is ctx as a limited token's vm grant leaves it, with jd-capsw the
// one network its network grant reaches.
func confined() context.Context {
	c := common.Confinement{Token: "worker", Labels: []common.Label{{Property: "example:role", Value: "tenant-vm"}}}
	c.Switch = func(_ context.Context, name string) error {
		if name == "jd-capsw" {
			return nil
		}
		return c.Refuse(name + " is not a tenant network")
	}
	return common.WithConfinement(context.Background(), c)
}

func TestAConfinedPUTMakesOnlyALabelledGuestOnItsNetwork(t *testing.T) {
	m, _, s := labelledMaker()
	m.switches = append(m.switches, "public")
	for name, req := range map[string]CreateRequest{
		"no label":       {Image: "debian-13"},
		"another label":  {Image: "debian-13", Properties: map[string]string{"example:role": "cluster"}},
		"another switch": {Image: "debian-13", Switch: "public", Properties: tenantLabels},
	} {
		_, err := s.Ensure(confined(), "tenant-7", req)
		wantAppError(t, err, http.StatusForbidden, "worker")
		if len(m.calls) != 0 {
			t.Fatalf("%s: ran %v", name, m.calls)
		}
	}
	req := made
	req.Properties = tenantLabels
	ensured, err := s.Ensure(confined(), "tenant-7", req)
	if err != nil || !ensured.Changed {
		t.Fatalf("ensured = %+v, %v", ensured, err)
	}
	// Again, as the client retries: no change.
	again, err := s.Ensure(confined(), "tenant-7", req)
	if err != nil || again.Changed || again.Differences != nil {
		t.Errorf("again = %+v, %v", again, err)
	}
	// A PUT that drops the label is refused, not read as unlabelling.
	dropped := made
	dropped.Properties = map[string]string{"example:instance": "7"}
	_, err = s.Ensure(confined(), "tenant-7", dropped)
	wantAppError(t, err, http.StatusForbidden, "must carry example:role=tenant-vm")
	// A guest that is there and does not carry the label is not one to PUT.
	_, err = s.Ensure(confined(), "existing", CreateRequest{Image: "debian-13", Properties: tenantLabels})
	wantAppError(t, err, http.StatusForbidden, "its vm grants do not match")
}

func TestEnsureSaysWhereTheLabelsDiffer(t *testing.T) {
	_, p, s := labelledMaker()
	req := made
	req.Properties = tenantLabels
	if _, err := s.Ensure(context.Background(), "tenant-7", req); err != nil {
		t.Fatal(err)
	}
	p.on["tank/vm/tenant-7"]["example:extra"] = "operator's"
	req.Properties = map[string]string{"example:role": "tenant-vm", "example:instance": "8", "example:new": "x"}
	ensured, err := s.Ensure(context.Background(), "tenant-7", req)
	if err != nil || ensured.Changed {
		t.Fatalf("ensured = %+v, %v", ensured, err)
	}
	var fields []string
	for _, d := range ensured.Differences {
		if strings.HasPrefix(d.Field, "properties.") {
			fields = append(fields, d.Field+"="+d.Have)
		}
	}
	if !slices.Equal(fields, []string{"properties.example:instance=7", "properties.example:new=(not set)"}) {
		t.Errorf("differences = %v", fields)
	}
}
