// Package wfpguard manages persistent, application-path scoped experimental
// WFP guards. A guard alone does not establish application coverage, DNS
// protection, proxy identity, or safe process lifecycle.
package wfpguard

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"reflect"
	"strings"
	"unsafe"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
)

type Guard struct {
	path     string
	port     uint16
	provider wf.ProviderID
	sublayer wf.SublayerID
	ids      [4]wf.RuleID
}

// New creates an identity scoped to one executable and one authorized port.
// Paths are WFP AppIDs, not process-tree identities.
func New(path string, port uint16) (*Guard, error) {
	if port == 0 || strings.TrimSpace(path) == "" {
		return nil, errors.New("invalid guard target")
	}
	p, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	g := &Guard{path: p, port: port}
	g.provider = wf.ProviderID(guid(p, port, "provider"))
	g.sublayer = wf.SublayerID(guid(p, port, "sublayer"))
	for i := range g.ids {
		g.ids[i] = wf.RuleID(guid(p, port, fmt.Sprintf("rule-%d", i)))
	}
	return g, nil
}

func guid(path string, port uint16, tag string) windows.GUID {
	h := sha256.Sum256([]byte(fmt.Sprintf("ProcCage-WFP-v1\x00%s\x00%d\x00%s", strings.ToLower(filepath.Clean(path)), port, tag)))
	h[6] = (h[6] & 0x0f) | 0x50
	h[8] = (h[8] & 0x3f) | 0x80
	return windows.GUID{Data1: binary.BigEndian.Uint32(h[:4]), Data2: binary.BigEndian.Uint16(h[4:6]), Data3: binary.BigEndian.Uint16(h[6:8]), Data4: [8]byte(h[8:16])}
}

func (g *Guard) rules(appID string) []*wf.Rule {
	app := func() *wf.Match { return &wf.Match{Field: wf.FieldALEAppID, Op: wf.MatchTypeEqual, Value: appID} }
	remote := func(op wf.MatchType) *wf.Match {
		return &wf.Match{Field: wf.FieldIPRemoteAddress, Op: op, Value: netip.MustParseAddr("127.0.0.1")}
	}
	proto := func(op wf.MatchType) *wf.Match { return &wf.Match{Field: wf.FieldIPProtocol, Op: op, Value: uint8(6)} }
	conditions := [][]*wf.Match{
		{app(), remote(wf.MatchTypeNotEqual)},
		{app(), remote(wf.MatchTypeEqual), proto(wf.MatchTypeNotEqual)},
		{app(), remote(wf.MatchTypeEqual), proto(wf.MatchTypeEqual), {Field: wf.FieldIPRemotePort, Op: wf.MatchTypeNotEqual, Value: g.port}},
		{app()},
	}
	out := make([]*wf.Rule, 4)
	for i := range out {
		layer := wf.LayerALEAuthConnectV4
		if i == 3 {
			layer = wf.LayerALEAuthConnectV6
		}
		out[i] = &wf.Rule{ID: g.ids[i], Provider: g.provider, Sublayer: g.sublayer, Name: fmt.Sprintf("ProcCage guard %d", i), Layer: layer, Weight: 10, Action: wf.ActionBlock, Persistent: true, Conditions: conditions[i]}
	}
	return out
}

// Install refuses pre-existing identities rather than taking ownership of
// unknown resources. A failure may leave partial resources if rollback fails;
// callers must treat any error as unprotected and recover explicitly.
func (g *Guard) Install() error {
	s, err := wf.New(&wf.Options{Name: "ProcCage guard"})
	if err != nil {
		return err
	}
	defer s.Close()
	appID, err := wf.AppID(g.path)
	if err != nil {
		return err
	}
	if err = s.AddProvider(&wf.Provider{ID: g.provider, Name: "ProcCage guard", Persistent: true}); err != nil {
		return fmt.Errorf("create provider: %w", err)
	}
	providerAdded := true
	sublayerAdded := false
	var added []wf.RuleID
	rollback := func() error {
		var errs []error
		for i := len(added) - 1; i >= 0; i-- {
			if e := s.DeleteRule(added[i]); e != nil {
				errs = append(errs, e)
			}
		}
		if sublayerAdded {
			if e := s.DeleteSublayer(g.sublayer); e != nil {
				errs = append(errs, e)
			}
		}
		if providerAdded {
			if e := s.DeleteProvider(g.provider); e != nil {
				errs = append(errs, e)
			}
		}
		return errors.Join(errs...)
	}
	if err = s.AddSublayer(&wf.Sublayer{ID: g.sublayer, Provider: g.provider, Name: "ProcCage guard", Weight: 1, Persistent: true}); err != nil {
		return errors.Join(err, rollback())
	}
	sublayerAdded = true
	for _, rule := range g.rules(appID) {
		if err = s.AddRule(rule); err != nil {
			return errors.Join(err, rollback())
		}
		added = append(added, rule.ID)
	}
	return nil
}

// CheckRules verifies the stored rule definitions. It does not prove that all
// application traffic is covered or that a selected exit is in use.
func (g *Guard) CheckRules() error {
	s, err := wf.New(&wf.Options{Name: "ProcCage guard check"})
	if err != nil {
		return err
	}
	defer s.Close()
	appID, err := wf.AppID(g.path)
	if err != nil {
		return err
	}
	want := g.rules(appID)
	all, err := s.Rules()
	if err != nil {
		return err
	}
	found := 0
	for _, actual := range all {
		for _, expected := range want {
			if actual.ID == expected.ID {
				if !equivalent(actual, expected) {
					return errors.New("guard rule differs from expected definition")
				}
				found++
			}
		}
	}
	if found != len(want) {
		return errors.New("guard rules incomplete")
	}
	return nil
}

func equivalent(a, b *wf.Rule) bool {
	if a.Provider != b.Provider || a.Sublayer != b.Sublayer || a.Layer != b.Layer || a.Action != b.Action || !a.Persistent || a.Disabled || len(a.Conditions) != len(b.Conditions) {
		return false
	}
	used := make([]bool, len(a.Conditions))
	for _, expected := range b.Conditions {
		found := false
		for i, actual := range a.Conditions {
			if !used[i] && reflect.DeepEqual(actual, expected) {
				used[i] = true
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// Remove deletes only this guard's exact identifiers, after checking ownership
// and rule contents. The caller must first ensure no protected process can use
// the network: removal intentionally takes away protection.
func (g *Guard) Remove() error {
	active, err := targetRunning(g.path)
	if err != nil {
		return fmt.Errorf("无法确认目标进程状态，保留保护: %w", err)
	}
	if active {
		return errors.New("目标进程仍在运行，保留保护")
	}
	s, err := wf.New(&wf.Options{Name: "ProcCage guard removal"})
	if err != nil {
		return err
	}
	defer s.Close()
	appID, err := wf.AppID(g.path)
	if err != nil {
		return err
	}
	wanted := g.rules(appID)
	all, err := s.Rules()
	if err != nil {
		return err
	}
	var owned []wf.RuleID
	for _, actual := range all {
		for _, expected := range wanted {
			if actual.ID == expected.ID {
				if !equivalent(actual, expected) {
					return errors.New("refusing to remove a mismatched guard rule")
				}
				owned = append(owned, actual.ID)
			}
		}
	}
	sublayers, err := s.Sublayers()
	if err != nil {
		return err
	}
	hasSublayer := false
	for _, sl := range sublayers {
		if sl.ID == g.sublayer {
			if sl.Provider != g.provider {
				return errors.New("refusing to remove a mismatched sublayer")
			}
			hasSublayer = true
		}
	}
	providers, err := s.Providers()
	if err != nil {
		return err
	}
	hasProvider := false
	for _, p := range providers {
		if p.ID == g.provider {
			if p.Name != "ProcCage guard" {
				return errors.New("refusing to remove a mismatched provider")
			}
			hasProvider = true
		}
	}
	for _, id := range owned {
		if err = s.DeleteRule(id); err != nil {
			return err
		}
	}
	if hasSublayer {
		if err = s.DeleteSublayer(g.sublayer); err != nil {
			return err
		}
	}
	if hasProvider {
		if err = s.DeleteProvider(g.provider); err != nil {
			return err
		}
	}
	return nil
}

// targetRunning fails closed if a same-named process cannot be inspected.
// A caller must separately account for other protected executable paths.
func targetRunning(path string) (bool, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), filepath.Base(path)) {
			continue
		}
		h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if e != nil {
			if e == windows.ERROR_INVALID_PARAMETER {
				continue
			}
			return false, e
		}
		buf := make([]uint16, 32768)
		n := uint32(len(buf))
		e = windows.QueryFullProcessImageName(h, 0, &buf[0], &n)
		windows.CloseHandle(h)
		if e != nil {
			return false, e
		}
		if strings.EqualFold(filepath.Clean(windows.UTF16ToString(buf[:n])), filepath.Clean(path)) {
			return true, nil
		}
	}
	if err != windows.ERROR_NO_MORE_FILES {
		return false, err
	}
	return false, nil
}
