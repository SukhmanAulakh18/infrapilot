package service

import (
	"context"
	"errors"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

// existing is a platform where the resource was already there and every write is counted.
type existing struct{ applies, repairs int }

func (b *existing) Has(context.Context, reconciler.Desired) (bool, error) { return true, nil }
func (b *existing) Apply(context.Context, uint64, reconciler.Desired) error {
	b.applies++
	return nil
}
func (b *existing) Repair(context.Context, uint64, reconciler.Desired) error {
	b.repairs++
	return nil
}

// A resource someone else made is left alone until people decide, with the same approvals as the original,
// that InfraPilot takes it over. Taking over writes nothing to the platform.
func TestAnExistingResourceIsOnlyTakenOverWhenPeopleApproveIt(t *testing.T) {
	s, orig := approvedProd(t)
	be := &existing{}
	r := reconciler.New(s.ApprovedSource(), be, 5, 3)
	r.Repairs = s.RepairSource()

	res, err := r.Pass(bg)
	if err != nil || len(res.Unmanaged) != 1 || res.Unmanaged[0] != orig.ID {
		t.Fatalf("an existing, unowned resource is reported, not adopted: %+v %v", res, err)
	}

	ad, err := s.RequestAdopt(bg, dev, orig.ID)
	if err != nil || !ad.Adopt || ad.RepairOf != orig.ID || ad.Needed != 2 {
		t.Fatalf("%+v %v", ad, err)
	}
	if _, err := s.RequestRepair(bg, dev, orig.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("one open follow-up per resource: %v", err)
	}
	if _, err := s.Approve(bg, dev, ad.ID); !errors.Is(err, ErrDenied) {
		t.Fatalf("the requester cannot approve their own adoption: %v", err)
	}
	if _, err := s.Approve(bg, agent, ad.ID); !errors.Is(err, ErrDenied) {
		t.Fatalf("an agent cannot approve an adoption: %v", err)
	}
	if _, err := s.Approve(bg, pa1, ad.ID); err != nil {
		t.Fatal(err)
	}
	if res, _ = r.Pass(bg); len(res.Repaired) != 0 || len(res.Unmanaged) != 1 {
		t.Fatalf("one of two approvals in prod adopts nothing: %+v", res)
	}
	if _, err := s.Approve(bg, pa2, ad.ID); err != nil {
		t.Fatal(err)
	}

	res, err = r.Pass(bg)
	if err != nil || len(res.Repaired) != 1 || res.Repaired[0] != ad.ID {
		t.Fatalf("the approved adoption runs: %+v %v", res, err)
	}
	if be.repairs != 0 || be.applies != 0 {
		t.Fatalf("adopting must not write to the platform: applies=%d repairs=%d", be.applies, be.repairs)
	}
	if got, _ := s.Status(bg, pa1, ad.ID); got.Status != Adopted {
		t.Fatalf("status %s", got.Status)
	}
	if res, _ = r.Pass(bg); len(res.Unmanaged) != 0 {
		t.Fatalf("after adoption it is managed: %+v", res)
	}

	// From here it is like any other resource: a repair is allowed and now acts on it.
	rep, err := s.RequestRepair(bg, dev, orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(bg, pa1, rep.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(bg, pa2, rep.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Pass(bg); err != nil || be.repairs != 1 {
		t.Fatalf("a repair after adoption reaches the platform: repairs=%d %v", be.repairs, err)
	}
}

// Adopting something that is already managed, or that is gone, is closed as failed and changes nothing.
func TestAdoptingSomethingAlreadyManagedFailsWithoutWriting(t *testing.T) {
	s, orig := approvedProd(t)
	be := &existing{}
	r := reconciler.New(s.ApprovedSource(), be, 5, 3)
	r.Repairs = s.RepairSource()
	if err := s.ApprovedSource().(reconciler.OwnerRecorder).Own(bg, orig.ID); err != nil { // someone made it through InfraPilot
		t.Fatal(err)
	}
	ad, _ := s.RequestAdopt(bg, dev, orig.ID)
	_, _ = s.Approve(bg, pa1, ad.ID)
	_, _ = s.Approve(bg, pa2, ad.ID)
	if _, err := r.Pass(bg); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Status(bg, pa1, ad.ID); got.Status != AdoptFailed || be.repairs != 0 {
		t.Fatalf("status %s repairs %d", got.Status, be.repairs)
	}
}
