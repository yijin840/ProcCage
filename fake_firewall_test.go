package main

import (
	"errors"
	"sync"
)

// fakeFirewall records what the gate asked of the firewall, and how often.
//
// Every real call spawns PowerShell, so a test that drives reconcile repeatedly
// would otherwise spend its budget on process creation and time out - a failure
// that says nothing about the logic under test. The fake keeps the assertions on
// the decisions (was a block installed, was it verified, was it pruned) and lets
// call counts be asserted, which is what the "do not flap" tests actually need.
type fakeFirewall struct {
	mu sync.Mutex

	ensureCalls  int
	verifyCalls  int
	removeCalls  int
	lastPaths    []string
	ensureErr    error
	verifyErr    error
	removeErr    error
	countErr     error
	ruleCount    int
}

func (f *fakeFirewall) EnsureBlocked(paths []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensureCalls++
	f.lastPaths = append([]string{}, paths...)
	return f.ensureErr
}

func (f *fakeFirewall) VerifyBlocked(paths []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verifyCalls++
	return f.verifyErr
}

func (f *fakeFirewall) RemoveAll() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removeCalls++
	return f.removeErr
}

func (f *fakeFirewall) CountRules() (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.countErr != nil {
		return 0, f.countErr
	}
	return f.ruleCount, nil
}

func (f *fakeFirewall) counters() (ensure, verify, remove int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ensureCalls, f.verifyCalls, f.removeCalls
}

// errFirewallDown simulates a machine where the firewall cannot be inspected.
var errFirewallDown = errors.New("firewall service unavailable")
// errFirewallNotInForce is a confirmed absence: the probe ran and the rule is
// not effective. It must be distinguishable from errFirewallDown, where nothing
// could be determined.
var errFirewallNotInForce = errors.New("rule not in force")
