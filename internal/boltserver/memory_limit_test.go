package boltserver

import "testing"

func TestQueryThatNeedsTooMuchMemoryIsATransientError(t *testing.T) {
	address, _ := startServer(t)
	driver := newDriver(t, address)
	err := runForError(t, driver, "", "RETURN size(range(0, 9223372036854775807))")
	if want := "Neo.TransientError.General.MemoryPoolOutOfMemoryError"; err.Code != want {
		t.Errorf("code %s, want %s", err.Code, want)
	}
	if want := "51N72"; err.GqlStatus != want {
		t.Errorf("GQL status %s, want %s", err.GqlStatus, want)
	}
}
