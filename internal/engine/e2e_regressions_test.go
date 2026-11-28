package engine

import (
	"testing"
)

func TestAnEmptyAppDoesNotPreventDeletingItsExit(t *testing.T) {
	r := newBoundaryRig(t)
	r.must(r.e.NewGroup("Empty", "google", ""))
	r.assertInvariants()
	if errs := r.e.DeleteRoute("google"); len(errs) > 0 {
		t.Errorf("empty app prevented deleting its exit: %v", errs)
	}
	r.assertInvariants()
}
func TestABroaderAppCannotStealTrafficFromAClosedProtectedRoute(t *testing.T) {
	r := newBoundaryRig(t)
	r.apply(boundaryAccountRules())
	r.assertInvariants()
	r.e.SetGate("claude", true)
	r.claude = ""
	r.assertInvariants()
	// The app appears before the text; a closed account route must not leak
	// through a more general application which happens to claim its domain.
	r.must(r.e.AddCustomApp("google", "Broad", "claude.ai"))
	r.assertInvariants()
	r.expect("claude.ai:443", "")
	r.e.SetGate("claude", false)
	r.claude = "UK 01"
	r.assertInvariants()
	r.expect("claude.ai:443", "UK 01")
}
