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
