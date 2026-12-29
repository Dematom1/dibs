package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func workflow(t *testing.T, name string) map[string]any {
	t.Helper()
	return workflowFile(t, filepath.Join(".github", "workflows", name+".yml"))
}

func workflowFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func object(v any) map[string]any { m, _ := v.(map[string]any); return m }
func list(v any) []any            { a, _ := v.([]any); return a }
func require(t *testing.T, ok bool, message string) {
	t.Helper()
	if !ok {
		t.Error(message)
	}
}

func runs(job any) []string {
	var out []string
	for _, step := range list(object(job)["steps"]) {
		if run, ok := object(step)["run"].(string); ok {
			out = append(out, run)
		}
	}
	return out
}

func hasRun(job any, command string) bool {
	for _, raw := range list(object(job)["steps"]) {
		step := object(raw)
		run, _ := step["run"].(string)
		if strings.TrimSpace(run) == command && step["if"] == nil {
			return true
		}
	}
	return false
}

// uncommented drops each line's shell comment, which starts at a word that begins with #, before commands are split.
func uncommented(run string) string {
	lines := strings.Split(run, "\n")
	for i, line := range lines {
		for j := 0; j < len(line); j++ {
			if line[j] == '#' && (j == 0 || line[j-1] == ' ' || line[j-1] == '\t') {
				lines[i] = line[:j]
				break
			}
		}
	}
	return strings.Join(lines, "\n")
}

func installsPackage(run, packageName string) bool {
	for _, command := range strings.FieldsFunc(uncommented(run), func(r rune) bool { return r == '\n' || r == '&' || r == '|' || r == ';' }) {
		fields := strings.Fields(strings.TrimSpace(command))
		for i, field := range fields {
			if strings.HasPrefix(field, "#") {
				fields = fields[:i]
				break
			}
		}
		if len(fields) == 0 {
			continue
		}
		if fields[0] == "sudo" {
			fields = fields[1:]
		}
		if len(fields) < 3 || (fields[0] != "apt" && fields[0] != "apt-get") {
			continue
		}
		install := -1
		for i, field := range fields[1:] {
			if field == "install" {
				install = i + 1
				break
			}
		}
		if install < 0 {
			continue
		}
		for _, field := range fields[install+1:] {
			if field == packageName {
				return true
			}
		}
	}
	return false
}

func TestInstallsPackage(t *testing.T) {
	for _, tc := range []struct {
		name, run string
		want      bool
	}{
		{"apt-get package", "sudo apt-get install -y --no-install-recommends tmux", true},
		{"apt package", "apt install tmux", true},
		{"unrelated commands", "echo apt-get install; echo tmux", false},
		{"comment", "# sudo apt-get install tmux", false},
		{"inline comment", "sudo apt-get install -y # tmux", false},
		{"commented-out CI command", "# sudo apt-get update && sudo apt-get install -y --no-install-recommends tmux && tmux -V", false},
		{"trailing comment after a chain", "sudo apt-get update # && sudo apt-get install -y tmux", false},
		{"real install after a commented line", "# install tmux\nsudo apt-get install -y tmux", true},
		{"package in another command", "sudo apt-get install -y git && echo tmux", false},
		{"not exact package", "sudo apt-get install tmux-tools", false},
		{"update is not install", "sudo apt-get update tmux", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := installsPackage(tc.run, "tmux"); got != tc.want {
				t.Fatalf("installsPackage(%q) = %v, want %v", tc.run, got, tc.want)
			}
		})
	}
}

func TestWorkflowActionPinsAndTrustBoundaries(t *testing.T) {
	paths, err := filepath.Glob(".github/workflows/*.y*ml")
	if err != nil || len(paths) == 0 {
		t.Fatalf("workflows: %v, %v", paths, err)
	}
	pinned := regexp.MustCompile(`^[^@]+@[0-9a-f]{40}$`)
	checkUse := func(value any) {
		t.Helper()
		uses, _ := value.(string)
		if uses != "" && !strings.HasPrefix(uses, "./") && !pinned.MatchString(uses) {
			t.Errorf("action or reusable workflow is not SHA-pinned: %q", uses)
		}
	}
	for _, path := range paths {
		doc := workflowFile(t, path)
		jobs := object(doc["jobs"])
		for _, raw := range jobs {
			checkUse(object(raw)["uses"])
			for _, step := range list(object(raw)["steps"]) {
				uses, _ := object(step)["uses"].(string)
				checkUse(uses)
				with := object(object(step)["with"])
				if strings.Contains(uses, "actions/checkout") {
					require(t, with["persist-credentials"] == false, "checkout credentials must not persist")
				}
				if strings.Contains(uses, "actions/setup-go") {
					require(t, with["go-version-file"] == "go.mod", "Go version must come from go.mod")
				}
			}
		}
	}
}

func TestCIWorkflowRequiredCoverage(t *testing.T) {
	doc := workflow(t, "ci")
	require(t, object(doc["concurrency"])["cancel-in-progress"] == "${{ github.event_name == 'pull_request' }}", "main push runs must not cancel earlier validations")
	jobs := object(doc["jobs"])
	check, testJob, integration := jobs["check"], jobs["test"], jobs["integration"]
	matrix := object(object(object(testJob)["strategy"])["matrix"])
	gotOS := map[any]bool{}
	for _, os := range list(matrix["os"]) {
		gotOS[os] = true
	}
	require(t, gotOS["ubuntu-24.04"] && gotOS["macos-15"] && len(gotOS) == 2, "race tests must cover Ubuntu 24.04 and macOS 15")
	require(t, object(testJob)["runs-on"] == "${{ matrix.os }}", "test job must run on each matrix OS")
	var releaseCheck bool
	for _, raw := range list(object(check)["steps"]) {
		step := object(raw)
		if step["uses"] == "goreleaser/goreleaser-action@9c156ee8a17a598857849441385a2041ef570552" {
			with := object(step["with"])
			releaseCheck = with["version"] == "v2.20.0" && with["args"] == "check"
		}
	}
	require(t, releaseCheck, "CI must validate the release configuration with pinned GoReleaser")
	for _, pair := range []struct {
		job     any
		command string
	}{
		{check, "just lint"}, {check, "just cross"}, {check, "just deps-check"}, {check, "just vulncheck"},
		{testJob, "just test"}, {testJob, "just build"}, {integration, "just integration"}, {integration, "just pr-owner-integration"},
		{integration, ".claude/skills/verify/verify.py local --evidence \"$RUNNER_TEMP/verify/local\""}, {integration, ".claude/skills/verify/verify.py ssh --evidence \"$RUNNER_TEMP/verify/ssh\""}, {integration, ".claude/skills/verify/verify.py adapters --evidence \"$RUNNER_TEMP/verify/adapters\""},
	} {
		require(t, hasRun(pair.job, pair.command), "missing CI command: "+pair.command)
	}
	steps := list(object(integration)["steps"])
	tmuxInstall, treehouseInstall, integrationRun := -1, -1, -1
	for i, raw := range steps {
		step := object(raw)
		run, _ := step["run"].(string)
		var commands []string
		for _, line := range strings.Split(run, "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") {
				commands = append(commands, line)
			}
		}
		install, path := -1, -1
		for j, command := range commands {
			if command == "go install github.com/kunchenguid/treehouse/v3@v3.1.5" {
				install = j
			}
			if command == `echo "$(go env GOPATH)/bin" >> "$GITHUB_PATH"` {
				path = j
			}
		}
		if install >= 0 && path > install {
			treehouseInstall = i
		}
		if tmuxInstall < 0 && installsPackage(run, "tmux") {
			tmuxInstall = i
		}
		if run == "just integration" {
			integrationRun = i
		}
	}
	require(t, tmuxInstall >= 0 && integrationRun > tmuxInstall,
		"integration must install tmux before running integration")
	require(t, treehouseInstall >= 0 && integrationRun > treehouseInstall,
		"integration must install pinned treehouse, add GOPATH/bin to PATH, then run integration")
	required := object(jobs["main-required-ci"])
	gotNeeds := map[any]bool{}
	for _, need := range list(required["needs"]) {
		gotNeeds[need] = true
	}
	require(t, len(gotNeeds) == 3 && gotNeeds["check"] && gotNeeds["test"] && gotNeeds["integration"], "required CI gate must depend on all CI jobs")
	require(t, required["if"] == "${{ always() }}" && hasRun(required, `jq -e 'all(.[]; .result == "success")' <<< "$RESULTS"`), "required CI gate must fail unless every job succeeds")
}

func TestFormalWorkflowInstallsJustBeforeUse(t *testing.T) {
	steps := list(object(object(workflow(t, "formal")["jobs"])["formal"])["steps"])
	setup, invocation := -1, -1
	for i, raw := range steps {
		step := object(raw)
		if step["uses"] == "extractions/setup-just@f8a3cce218d9f83db3a2ecd90e41ac3de6cdfd9b" {
			setup = i
		}
		if run, ok := step["run"].(string); ok && strings.Contains(run, "just formal") {
			invocation = i
		}
	}
	require(t, setup >= 0 && invocation > setup, "formal workflow must install just before invoking its recipe")
}

func TestContributionWorkflowRunsForEveryPullRequestChange(t *testing.T) {
	doc, _ := contribution(t)
	pullRequest := object(object(doc["on"])["pull_request"])
	wantEvents := map[any]bool{"opened": true, "edited": true, "synchronize": true, "reopened": true, "ready_for_review": true}
	gotEvents := map[any]bool{}
	for _, event := range list(pullRequest["types"]) {
		gotEvents[event] = true
	}
	require(t, len(gotEvents) == len(wantEvents), "contribution checks must use the complete required PR event set")
	for event := range wantEvents {
		require(t, gotEvents[event], "contribution checks missing PR event: "+event.(string))
	}
	require(t, pullRequest["paths"] == nil && pullRequest["paths-ignore"] == nil, "contribution checks must run for every PR path")
	concurrency := object(doc["concurrency"])
	wantGroup := "contribution-${{ github.event.pull_request.number }}-${{ (github.event.action == 'opened' || github.event.action == 'edited') && github.run_id || 'head-change' }}"
	require(t, concurrency["group"] == wantGroup, "body-bearing events must keep their own contribution runs")
}
