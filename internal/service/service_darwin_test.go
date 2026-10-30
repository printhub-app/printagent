//go:build darwin

package service

import (
	"fmt"
	"strings"
	"testing"
)

// printJob is what launchctl print said of a test agent on macOS 27, cut short. The blocks inside
// have their own state, which is not the state of the job.
func printJob(state, last string) string {
	return fmt.Sprintf(`gui/501/printagent = {
	active count = 1
	path = /tmp/printagent-test/printagent.plist
	type = LaunchAgent
	state = %s

	arguments = {
		/tmp/printagent-test/bin/printagent
		service
		run
	}

	minimum runtime = 60
	exit timeout = 20
	runs = 4
	%s

	semaphores = {
		successful exit => 0
	}

	resource coalition = {
		ID = 152599
		type = resource
		state = active
	}
}
`, state, last)
}

func TestJobState(t *testing.T) {
	for _, c := range []struct{ state, last, want string }{
		{"running", "last exit code = (never exited)", "en marche"},
		{"spawn scheduled", "last terminating signal = Killed: 9", "redémarrage dans moins d'une minute"},
		{"not running", "last exit code = 0", "arrêté (voir le journal)"},
		{"not running", "last exit code = 3", "arrêté"},
		{"waiting", "last exit code = 0", "waiting"},
	} {
		if got := jobState(printJob(c.state, c.last)); got != c.want {
			t.Errorf("state %q, %q: got %q, want %q", c.state, c.last, got, c.want)
		}
	}
}

func TestDisabled(t *testing.T) {
	list := "\n\tdisabled services = {\n\t\t\"com.apple.ftpd\" => disabled\n\t\t\"printagent\" => enabled\n\t}\n"
	if disabled(list) {
		t.Error("printagent is enabled")
	}
	if !disabled(strings.Replace(list, `"printagent" => enabled`, `"printagent" => disabled`, 1)) {
		t.Error("printagent is disabled")
	}
	if !disabled("\t\t\"printagent\" => true\n") {
		t.Error("older systems write true for disabled")
	}
	if disabled("\t\t\"printagent.test\" => disabled\n") || disabled("") {
		t.Error("only the job of the agent counts")
	}
}
