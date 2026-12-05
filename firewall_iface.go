package main

// guardFirewall is the firewall capability the gate depends on.
//
// It exists as an interface for one concrete reason: every call shells out to
// PowerShell, which takes hundreds of milliseconds. A test that drives reconcile
// several times would spend its whole budget waiting on process creation, and a
// timeout failure tells the reader nothing about correctness. Injecting a fake
// keeps the tests about decisions (install, verify, prune ordering) rather than
// about how fast this machine spawns a shell.
//
// The production implementation is *fallback.Firewall; there is exactly one, so
// this does not create a second behaviour to keep in sync.
type guardFirewall interface {
	// EnsureBlocked installs an outbound block for each path and prunes rules
	// that are no longer managed.
	EnsureBlocked(paths []string) error
	// VerifyBlocked confirms the block is really in force: present in the active
	// policy store, scoped to that exact executable, under an enabled profile.
	VerifyBlocked(paths []string) error
	// RemoveAll deletes every rule ProcCage owns.
	RemoveAll() error
	// CountRules reports how many owned rules exist.
	CountRules() (int, error)
}