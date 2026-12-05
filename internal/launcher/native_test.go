package launcher

import (
	"golang.org/x/sys/windows"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestBuildUserEnvironmentOverridesProxyOnly(t *testing.T) {
	input := utf16.Encode([]rune("Path=C:\\Windows\x00http_proxy=old\x00=C:=C:\\work\x00\x00"))
	out, err := buildUserEnvironment(&input[0], map[string]string{"HTTP_PROXY": "http://127.0.0.1:1234", "NO_PROXY": ""})
	if err != nil {
		t.Fatal(err)
	}
	decoded := string(utf16.Decode(out))
	for _, want := range []string{"Path=C:\\Windows\x00", "HTTP_PROXY=http://127.0.0.1:1234\x00", "NO_PROXY=\x00", "=C:=C:\\work\x00"} {
		if !strings.Contains(decoded, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(decoded, "http_proxy=old") || !strings.HasSuffix(decoded, "\x00\x00") {
		t.Fatal("invalid override or block terminator")
	}
}

func TestNativeStartRequiresProtectionGate(t *testing.T) {
	if _, err := StartNative("ignored.exe", nil, 17898, nil); err == nil {
		t.Fatal("launch without protection gate was accepted")
	}
}

func TestProtectionGatePanicFailsClosed(t *testing.T) {
	if err := callProtectionGate(func() error { panic("failure") }); err == nil {
		t.Fatal("panic accepted as protection")
	}
}

func TestCommandLinePreservesWindowsArguments(t *testing.T) {
	exe := `C:\Program Files\app.exe`
	args := []string{`--user-data-dir=C:\folder with spaces\`, `embedded"quote`, ""}
	got, err := windows.DecomposeCommandLine(buildCmdline(exe, args))
	if err != nil {
		t.Fatal(err)
	}
	want := append([]string{exe}, args...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}
