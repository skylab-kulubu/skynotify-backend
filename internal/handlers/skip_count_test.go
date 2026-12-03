package handlers

import "testing"

// Two counts run at once in a process; a third is refused at once, and a
// slot given back is taken again.
func TestSkipCountSlots(t *testing.T) {
	first, ok := takeSkipCountSlot()
	if !ok {
		t.Fatal("first slot refused")
	}
	second, ok := takeSkipCountSlot()
	if !ok {
		t.Fatal("second slot refused")
	}
	if _, ok := takeSkipCountSlot(); ok {
		t.Fatal("a third count was let run")
	}
	first()
	third, ok := takeSkipCountSlot()
	if !ok {
		t.Fatal("a slot given back was not taken again")
	}
	second()
	third()
	if errSkipCountBusy.Status != 503 {
		t.Errorf("busy = %d, want 503", errSkipCountBusy.Status)
	}
}
