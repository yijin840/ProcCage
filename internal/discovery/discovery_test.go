package discovery

import "testing"

func TestClassify(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{{`C:\Program Files\WindowsApps\OpenAI.Codex_1\app\ChatGPT.exe`, true}, {`C:\Program Files\WindowsApps\OpenAI.Codex_1\app\resources\codex.exe`, true}, {`D:\Apps\Antigravity\Antigravity.exe`, true}, {`D:\Other\ChatGPT.exe`, false}, {`C:\Windows\System32\node.exe`, false}}
	for _, tt := range tests {
		_, got := Classify(tt.path)
		if got != tt.want {
			t.Errorf("Classify(%q)=%v", tt.path, got)
		}
	}
}
