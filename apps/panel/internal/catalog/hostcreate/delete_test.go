package hostcreate

import "testing"

func TestDeleteHostSharedBindingAndQueueRollback(t *testing.T) {
	f := setup(t)
	p := f.profile(t, "xray", nil, nil, `{}`)
	a, err := f.create(t, p, 443, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.create(t, p, 443, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := NewWriter(f.db, f)
	if err = w.Delete(t.Context(), a.ID, a.ID.String()); err != nil {
		t.Fatal(err)
	}
	f.counts(t, 1, 1, 3)
	refusal(t, w.Delete(t.Context(), a.ID, a.ID.String()), "NOT_FOUND")
	f.counts(t, 1, 1, 3)
	f.fail = "queue"
	if err = w.Delete(t.Context(), b.ID, b.ID.String()); err == nil {
		t.Fatal("expected enqueue failure")
	}
	f.counts(t, 1, 1, 3)
	f.fail = ""
	if err = w.Delete(t.Context(), b.ID, b.ID.String()); err != nil {
		t.Fatal(err)
	}
	f.counts(t, 0, 0, 4)
}
