package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMonthlyReleaseGate(t *testing.T) {
	// Issue #82: scheduled merges only on the first Monday; manual previews on any day.
	doc := workflow(t, "weekly-release")
	on := object(doc["on"])
	schedule := list(on["schedule"])
	require(t, len(schedule) == 1 && object(schedule[0])["cron"] == "0 8 * * 1", "use the common Monday schedule")
	dryRun := object(object(object(on["workflow_dispatch"])["inputs"])["dry-run"])
	require(t, dryRun["type"] == "boolean" && dryRun["default"] == true, "dispatch must default to a dry run")
	jobs := object(doc["jobs"])
	gate, release := object(jobs["gate"]), object(jobs["release"])
	require(t, release["needs"] == "gate" && release["if"] == "needs.gate.outputs.run == 'true'", "the calendar must guard the merge job")
	require(t, object(release["with"])["dry-run"] == "${{ github.event_name == 'workflow_dispatch' && inputs.dry-run }}", "only manual runs can request a preview")
	steps := list(gate["steps"])
	if len(steps) != 1 || object(steps[0])["id"] != "calendar" || object(gate["outputs"])["run"] != "${{ steps.calendar.outputs.run }}" {
		t.Fatal("missing calendar output")
	}
	// Keep the workflow's date format and UTC selection on both BSD and GNU date.
	const clock = `date() {
		if [[ $OSTYPE == darwin* ]]; then /bin/date -j -f %Y-%m-%d "$1" "$DAY" "$2"
		else command date -d "$DAY" "$@"; fi
	}
	`
	for _, tc := range []struct{ event, day, want string }{
		{"schedule", "2026-06-01", "run=true"},
		{"schedule", "2026-12-07", "run=true"},
		{"schedule", "2026-06-08", "run=false"},
		{"schedule", "2026-12-14", "run=false"},
		{"schedule", "2026-12-01", "run=false"},
		{"workflow_dispatch", "2026-12-25", "run=true"},
	} {
		out := filepath.Join(t.TempDir(), "output")
		cmd := exec.Command("bash", "--noprofile", "--norc", "-ec", clock+object(steps[0])["run"].(string))
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TZ=UTC", "DAY=" + tc.day, "GITHUB_EVENT_NAME=" + tc.event, "GITHUB_OUTPUT=" + out}
		if log, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %s: %v: %s", tc.event, tc.day, err, log)
		}
		if got, err := os.ReadFile(out); err != nil || strings.TrimSpace(string(got)) != tc.want {
			t.Errorf("%s %s: output %q (%v), want %s", tc.event, tc.day, got, err, tc.want)
		}
	}
}

func TestReleaseLeftOpenFailsRun(t *testing.T) {
	// Issue #82: the reusable job can succeed without merging a blocked release.
	verify := object(object(workflow(t, "weekly-release")["jobs"])["verify"])
	require(t, verify["needs"] == "release" && verify["if"] == "github.event_name == 'schedule' || !inputs.dry-run", "verify real attempts, not previews")
	scripts := runs(verify)
	if len(scripts) != 1 {
		t.Fatal("missing release verification")
	}
	const release = "https://github.com/Dematom1/dibs/pull/46"
	for _, pending := range []string{"", release} {
		cmd := exec.Command("bash", "--noprofile", "--norc", "-ec", `gh() { echo "$PENDING"; }`+"\n"+scripts[0])
		cmd.Env = []string{"GITHUB_REPOSITORY=Dematom1/dibs", "RELEASE_AUTHOR=dematom1-oss-release[bot]", "PENDING=" + pending}
		log, err := cmd.CombinedOutput()
		if pending == "" && err != nil || pending != "" && (err == nil || !strings.Contains(string(log), pending)) {
			t.Fatalf("pending %q: %v, output %s", pending, err, log)
		}
	}
}
