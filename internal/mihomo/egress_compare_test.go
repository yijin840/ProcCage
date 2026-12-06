package mihomo

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ProcCage/internal/control"
)

// Opt-in comparison uses only owned child processes and the existing Clash listener.
func TestLiveTwoNodeEgressComparison(t *testing.T) {
	if os.Getenv("PROCCAGE_EGRESS_COMPARE") != "1" {
		t.Skip("explicit opt-in required")
	}
	core, err := LocateVergeCore()
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(filepath.Join(os.Getenv("APPDATA"), "io.github.clash-verge-rev.clash-verge-rev", "clash-verge.yaml"))
	if err != nil {
		t.Fatal("node source unavailable")
	}
	interfaces, err := PhysicalDefaultInterfaces()
	if err != nil {
		t.Fatal(err)
	}
	daily, err := control.ProbeEgress(7897)
	if err != nil {
		t.Fatal("daily Clash comparison unavailable")
	}
	t.Logf("日常 Clash 出口: %s (%s)", daily.IP, daily.Source)
	for _, node := range []string{"🇺🇸【北美洲】美国01原生丨直连【2x】", "🇺🇸【北美洲】美国02原生丨直连【2x】"} {
		var d DedicatedCore
		var result *control.EgressInfo
		for _, iface := range interfaces {
			listener, e := net.Listen("tcp4", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			port := listener.Addr().(*net.TCPAddr).Port
			listener.Close()
			if e = d.Start(core, source, node, port, iface); e != nil {
				continue
			}
			for i := 0; i < 50; i++ {
				owned, _ := d.OwnsListener(uint16(port))
				if owned {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			result, e = control.ProbeEgress(port)
			if stopErr := d.Stop(); stopErr != nil {
				t.Fatal(stopErr)
			}
			if e == nil {
				break
			}
		}
		if result == nil {
			t.Fatalf("%s 出口探测失败", node)
		}
		t.Logf("%s 出口: %s (%s)", node, result.IP, result.Source)
	}
}
