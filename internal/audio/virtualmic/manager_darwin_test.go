//go:build darwin

package virtualmic

import (
	"os/exec"
	"strings"
	"testing"
)

func TestBuildInstallAppleScriptParsesCleanly(t *testing.T) {
	script := buildInstallAppleScript(
		"/Library/Audio/Plug-Ins/HAL/BlackHole2ch.driver",
		"/Users/test/My App's Folder/VMic.app/Contents/Resources/BlackHole2ch.driver",
	)
	if !strings.HasPrefix(script, `do shell script "`) || !strings.HasSuffix(script, `" with administrator privileges`) {
		t.Fatalf("unexpected script wrapper: %s", script)
	}
	if !strings.Contains(script, "/usr/bin/killall -9 coreaudiod") || strings.Contains(script, "launchctl kickstart") {
		t.Fatalf("expected SIP-safe killall -9 coreaudiod, got: %s", script)
	}
	// Verify with macOS's own AppleScript compiler that syntax is 100% valid
	// without executing the script.
	cmd := exec.Command("/usr/bin/osacompile", "-o", t.TempDir()+"/install.scpt", "-e", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("osacompile rejected generated AppleScript: %v\nscript: %s\noutput: %s", err, script, string(out))
	}
}
