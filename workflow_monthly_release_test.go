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
	require(t, release["needs"] == "gate" && release["if"] == "needs.gate.outputs.run == 'true' && (inputs.dry-run || needs.gate.outputs.pr != '')", "real attempts need a calendar slot and a candidate; previews need only the slot")
	require(t, object(release["with"])["dry-run"] == "${{ github.event_name == 'workflow_dispatch' && inputs.dry-run }}", "only manual runs can request a preview")
	steps := list(gate["steps"])
	if len(steps) == 0 || object(steps[0])["id"] != "calendar" || object(gate["outputs"])["run"] != "${{ steps.calendar.outputs.run }}" {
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

func TestReleaseCandidate(t *testing.T) {
	// Issue #82: a mismatched release identity must not look like an empty month.
	gate := object(object(workflow(t, "weekly-release")["jobs"])["gate"])
	steps := list(gate["steps"])
	if len(steps) < 2 || object(steps[1])["id"] != "candidate" || object(gate["outputs"])["pr"] != "${{ steps.candidate.outputs.pr }}" {
		t.Fatal("missing candidate output")
	}
	step := object(steps[1])
	require(t, step["if"] == "steps.calendar.outputs.run == 'true' && !inputs.dry-run", "select only for a real merge attempt")
	const bot = "dematom1-oss-release[bot]"
	const release = "46\tfalse\tBot\t" + bot + "\tDematom1/dibs\trelease-please--branches--main--components--dibs\tchore(main): release 0.2.4"
	const next = "74\tfalse\tBot\t" + bot + "\tDematom1/dibs\trelease-please--branches--main--components--dibs\tchore(main): release 0.2.7"
	for _, tc := range []struct{ name, rows, login, want string }{
		{"empty month", "", bot, "pr="},
		{"release", release, bot, "pr=46"},
		{"draft", strings.Replace(release, "false", "true", 1), bot, "pr="},
		{"other title", strings.Replace(release, "chore(main): release 0.2.4", "ci: bump oss-workflows pin", 1), bot, "pr="},
		{"stale login", release, "github-actions[bot]", "::error::Release PR #46"},
		{"ambiguous", release + "\n" + next, bot, "::error::More than one"},
	} {
		cmd := exec.Command("bash", "--noprofile", "--norc", "-ec", `gh() { printf '%s' "$ROWS"; }`+"\n"+step["run"].(string))
		cmd.Env = []string{"GITHUB_REPOSITORY=Dematom1/dibs", "GITHUB_OUTPUT=/dev/stdout", "RELEASE_AUTHOR=" + tc.login, "ROWS=" + tc.rows}
		log, err := cmd.CombinedOutput()
		if strings.HasPrefix(tc.want, "::error::") {
			if err == nil || !strings.Contains(string(log), tc.want) {
				t.Errorf("%s: want failure with %q, got %v: %s", tc.name, tc.want, err, log)
			}
		} else if err != nil || strings.TrimSpace(string(log)) != tc.want {
			t.Errorf("%s: want %q, got %v: %s", tc.name, tc.want, err, log)
		}
	}
}

func TestReleaseLeftOpenFailsRun(t *testing.T) {
	// Issue #82: the shared job can succeed without merging. A later release PR must not affect this verdict.
	verify := object(object(workflow(t, "weekly-release")["jobs"])["verify"])
	needs := list(verify["needs"])
	require(t, len(needs) == 2 && needs[0] == "gate" && needs[1] == "release" && verify["if"] == "needs.gate.outputs.pr != ''", "verify the recorded candidate after the merge job")
	step := object(list(verify["steps"])[0])
	require(t, object(step["env"])["PR"] == "${{ needs.gate.outputs.pr }}", "verify the same PR, not the next one")
	const lookup = `gh() {
		[[ $* == 'api repos/Dematom1/dibs/pulls/46 --jq .merged' ]] || return 2
		echo "$MERGED"
	}`
	for _, merged := range []string{"false", "true"} {
		cmd := exec.Command("bash", "--noprofile", "--norc", "-ec", lookup+"\n"+step["run"].(string))
		cmd.Env = []string{"GITHUB_REPOSITORY=Dematom1/dibs", "PR=46", "MERGED=" + merged}
		log, err := cmd.CombinedOutput()
		if merged == "true" && err != nil || merged == "false" && (err == nil || !strings.Contains(string(log), "#46")) {
			t.Fatalf("merged=%s: %v, output %s", merged, err, log)
		}
	}
}
