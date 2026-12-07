package discovery

import "testing"

func TestClassify(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{{`C:\Program Files\WindowsApps\OpenAI.Codex_1\app\ChatGPT.exe`, true}, {`C:\Program Files\WindowsApps\OpenAI.Codex_1\app\resources\codex.exe`, false}, {`D:\Apps\Antigravity\Antigravity.exe`, true}, {`D:\Other\ChatGPT.exe`, false}, {`C:\Windows\System32\node.exe`, false}}
	for _, tt := range tests {
		_, got := Classify(tt.path)
		if got != tt.want {
			t.Errorf("Classify(%q)=%v", tt.path, got)
		}
	}
}

func TestPackageFamilyIgnoresVersion(t *testing.T) {
	a := PackageFamily(`C:\Program Files\WindowsApps\OpenAI.Codex_26.1_x64__publisher\app\ChatGPT.exe`)
	b := PackageFamily(`C:\Program Files\WindowsApps\OpenAI.Codex_27.2_x64__publisher\app\ChatGPT.exe`)
	if a != "openai.codex_publisher" || a != b {
		t.Fatalf("unexpected identities %q %q", a, b)
	}
	if PackageFamily(`C:\else\a_b_c_d_e\app.exe`) != "" {
		t.Fatal("non-MSIX path matched")
	}
}

func TestIsExcludedGenericApp(t *testing.T) {
	excluded := []string{
		`C:\Windows\explorer.exe`,
		`C:\Windows\System32\Taskmgr.exe`,
		`D:\workspace\projects\ProcCage\build\bin\ProcCage.exe`,
		`C:\Program Files\Clash Verge\clash-verge.exe`,
		`C:\Program Files\nodejs\node.exe`,
	}
	for _, p := range excluded {
		if !isExcludedGenericApp(p) {
			t.Errorf("expected %q to be excluded from generic discovery", p)
		}
	}
	allowed := []string{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Users\demo\AppData\Local\Programs\Microsoft VS Code\Code.exe`,
	}
	for _, p := range allowed {
		if isExcludedGenericApp(p) {
			t.Errorf("expected %q to be allowed in generic discovery", p)
		}
	}
}

func TestVisibleDesktopPIDsReusesCallback(t *testing.T) {
	// Go's Windows runtime has a fixed 2000-slot syscall callback table.
	// Exceeding 2000 calls proves visibleDesktopPIDs does not leak callbacks.
	for i := 0; i < 2100; i++ {
		_ = visibleDesktopPIDs()
	}
}
