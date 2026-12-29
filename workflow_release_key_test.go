package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const mergeAction = "Dematom1/oss-workflows/.github/actions/merge-release@3f82cc568bf12f2df3d8ee0de82be187643cf966"

// The release key rule: the private key is read only by the App-token step of a
// job bound to the main-only Environment, in a workflow no pull request can start.
func TestReleaseKeyOnlyInProtectedTokenSteps(t *testing.T) {
	files, err := filepath.Glob(".github/workflows/*.y*ml")
	if err != nil || len(files) == 0 {
		t.Fatalf("workflows: %v, %v", files, err)
	}
	// A schedule event need not carry the repository, so the merge job derives the name.
	mints := map[string]string{
		"release.yml/release-please": "${{ github.event.repository.name }}",
		"weekly-release.yml/release": "${{ steps.repository.outputs.name }}",
	}
	minted := map[string]int{}
	for _, file := range files {
		name := filepath.Base(file)
		doc := workflowFile(t, file)
		data, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		// Indexed and whole-context reads could carry the key without naming it.
		require(t, !regexp.MustCompile(`(?i)toJSON\(\s*secrets|secrets\s*(\[|\.\*)`).Match(data), name+": secrets must be read by name")
		allowed := 0
		for jobName, raw := range object(doc["jobs"]) {
			job := object(raw)
			_, inherits := job["secrets"].(string)
			require(t, !inherits, name+"/"+jobName+": must not inherit secrets")
			if job["environment"] != "trusted-main-automation" {
				continue
			}
			for _, raw := range list(job["steps"]) {
				step := object(raw)
				uses, _ := step["uses"].(string)
				if regexp.MustCompile(`^actions/create-github-app-token@[0-9a-f]{40}$`).MatchString(uses) &&
					object(step["with"])["private-key"] == "${{ secrets.RELEASE_APP_PRIVATE_KEY }}" {
					require(t, step["continue-on-error"] == nil && job["continue-on-error"] == nil, name+"/"+jobName+": a failed token must fail the job")
					allowed++
					requireScopedToken(t, name+"/"+jobName, job, step, mints[name+"/"+jobName])
				}
			}
		}
		// Actions matches secret names without regard to case.
		require(t, strings.Count(strings.ToUpper(string(data)), "RELEASE_APP_PRIVATE_KEY") == allowed, name+": the release key is read outside a protected token step")
		if allowed > 0 {
			minted[name] = allowed
			for event := range object(doc["on"]) {
				require(t, event == "push" || event == "schedule" || event == "workflow_dispatch", name+": "+event+" must not start a job holding the key")
			}
		}
	}
	require(t, len(minted) == 2 && minted["release.yml"] == 1 && minted["weekly-release.yml"] == 1, "release creation and the real merge each mint one token")
}

// requireScopedToken holds a mint to this repository and the two permissions a
// release needs. With an owner and no repository, the token would cover the
// whole installation.
func requireScopedToken(t *testing.T, where string, job, mint map[string]any, repositories string) {
	t.Helper()
	// The release work in both jobs reads steps.app.outputs.token.
	require(t, mint["id"] == "app", where+": the consumed token must be this mint")
	if repositories == "${{ steps.repository.outputs.name }}" {
		var script string
		for _, raw := range list(job["steps"]) {
			step := object(raw)
			if step["id"] == mint["id"] {
				break
			}
			if step["id"] == "repository" {
				script, _ = step["run"].(string)
			}
		}
		out := filepath.Join(t.TempDir(), "output")
		cmd := exec.Command("bash", "--noprofile", "--norc", "-ec", script)
		cmd.Env = []string{"GITHUB_REPOSITORY=Dematom1/dibs", "GITHUB_OUTPUT=" + out}
		log, err := cmd.CombinedOutput()
		got, readErr := os.ReadFile(out)
		require(t, err == nil && readErr == nil && string(got) == "name=dibs\n", where+": name this repository before minting: "+string(log))
	}
	with := object(mint["with"])
	want := map[string]any{
		"app-id": "${{ secrets.RELEASE_APP_ID }}", "private-key": "${{ secrets.RELEASE_APP_PRIVATE_KEY }}",
		"owner": "${{ github.repository_owner }}", "repositories": repositories,
		"permission-contents": "write", "permission-pull-requests": "write",
	}
	require(t, reflect.DeepEqual(with, want), fmt.Sprintf("%s: token inputs %v, want %v", where, with, want))
}

// Only a real merge from main may reach the job that holds the key: on the
// first Monday or by a dispatch with dry run off, and only with a candidate.
func TestReleaseMergeRouting(t *testing.T) {
	jobs := object(workflow(t, "weekly-release")["jobs"])
	steps := list(object(jobs["gate"])["steps"])
	calendar, candidate := object(steps[0]), object(steps[1])
	calendarRuns := map[[3]string]bool{}
	cases := 0
	for _, event := range []string{"schedule", "workflow_dispatch"} {
		// Expressions ignore case, so Main is the branch that would slip past them.
		for _, ref := range []string{"refs/heads/main", "refs/heads/Main", "refs/heads/fix", "refs/tags/v1.0.0"} {
			for _, day := range []string{"2026-06-01", "2026-06-08"} {
				out := filepath.Join(t.TempDir(), "output")
				cmd := exec.Command("bash", "--noprofile", "--norc", "-ec", clock+calendar["run"].(string))
				cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TZ=UTC", "DAY=" + day, "GITHUB_REF=" + ref, "GITHUB_EVENT_NAME=" + event, "GITHUB_OUTPUT=" + out}
				if log, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s %s %s: %v: %s", event, ref, day, err, log)
				}
				got, err := os.ReadFile(out)
				if err != nil {
					t.Fatal(err)
				}
				calendarRuns[[3]string{event, ref, day}] = strings.TrimSpace(string(got)) == "run=true"

				dryRuns := []any{true, false}
				if event == "schedule" {
					dryRuns = []any{nil}
				}
				for _, dry := range dryRuns {
					for _, open := range []string{"", "46"} {
						cases++
						values := map[string]any{
							"github.event_name": event, "github.ref": ref, "inputs.dry-run": dry,
							"steps.calendar.outputs.run": strconv.FormatBool(calendarRuns[[3]string{event, ref, day}]),
							"needs.gate.outputs.run":     strconv.FormatBool(calendarRuns[[3]string{event, ref, day}]),
						}
						pr := ""
						if truthy(expression(t, candidate["if"].(string), values)) {
							pr = open
						}
						values["needs.gate.outputs.pr"] = pr
						preview := truthy(expression(t, object(jobs["preview"])["if"].(string), values))
						merge := truthy(expression(t, object(jobs["release"])["if"].(string), values))
						main := ref == "refs/heads/main"
						wantPreview := main && event == "workflow_dispatch" && dry == true
						wantMerge := main && open != "" && (event == "schedule" && day == "2026-06-01" || event == "workflow_dispatch" && dry == false)
						if preview != wantPreview || merge != wantMerge {
							t.Errorf("%s %s %s dry-run=%v candidate=%q: preview=%v merge=%v, want %v %v", event, ref, day, dry, open, preview, merge, wantPreview, wantMerge)
						}
					}
				}
			}
		}
	}
	require(t, cases == 48, "every event, ref, day, dry-run value and candidate")

	for name, want := range map[string]map[string]string{
		"preview": {"dry-run": "true", "release-author": "${{ vars.RELEASE_APP_BOT_LOGIN }}"},
		"release": {"dry-run": "false", "release-author": "${{ steps.app.outputs.app-slug }}[bot]", "release-token": "${{ steps.app.outputs.token }}"},
	} {
		job := object(jobs[name])
		steps := list(job["steps"])
		merge := object(steps[0])
		for _, raw := range steps {
			if step := object(raw); step["uses"] == mergeAction {
				merge = step
			}
		}
		with := object(merge["with"])
		require(t, merge["uses"] == mergeAction && len(with) == len(want), name+": run the reviewed merge action")
		for input, value := range want {
			require(t, with[input] == value, name+": "+input+" must be "+value)
		}
		group := object(job["concurrency"])
		require(t, group["group"] == "merge-release-${{ github.repository }}" && group["cancel-in-progress"] == false, name+": merges and previews must not overlap")
	}
	require(t, object(jobs["preview"])["environment"] == nil, "a dry run holds no Environment")
	require(t, object(jobs["release"])["environment"] == "trusted-main-automation", "a real merge runs where the key is")
}

// expression evaluates the operators these job conditions use, with GitHub's
// case-insensitive string comparison. Anything else fails the test.
func expression(t *testing.T, source string, values map[string]any) any {
	t.Helper()
	text := strings.ReplaceAll(strings.ReplaceAll(source, "'", `"`), "dry-run", "dry_run")
	tree, err := parser.ParseExpr(strings.Join(strings.Fields(text), " "))
	if err != nil {
		t.Fatalf("%q: %v", source, err)
	}
	var eval func(ast.Expr) any
	eval = func(node ast.Expr) any {
		switch n := node.(type) {
		case *ast.ParenExpr:
			return eval(n.X)
		case *ast.BasicLit:
			value, err := strconv.Unquote(n.Value)
			if err != nil {
				t.Fatalf("%q: %v", source, err)
			}
			return value
		case *ast.SelectorExpr:
			path := n.Sel.Name
			for x := n.X; ; {
				if inner, ok := x.(*ast.SelectorExpr); ok {
					path, x = inner.Sel.Name+"."+path, inner.X
					continue
				}
				path = x.(*ast.Ident).Name + "." + path
				break
			}
			value, ok := values[strings.ReplaceAll(path, "dry_run", "dry-run")]
			if !ok {
				t.Fatalf("%q reads %s, which the cases do not set", source, path)
			}
			return value
		case *ast.UnaryExpr:
			if n.Op == token.NOT {
				return !truthy(eval(n.X))
			}
		case *ast.BinaryExpr:
			left, right := eval(n.X), eval(n.Y)
			a, aok := left.(string)
			b, bok := right.(string)
			switch {
			case n.Op == token.LAND:
				return truthy(left) && truthy(right)
			case n.Op == token.LOR:
				return truthy(left) || truthy(right)
			case n.Op == token.EQL && aok && bok:
				return strings.EqualFold(a, b)
			case n.Op == token.NEQ && aok && bok:
				return !strings.EqualFold(a, b)
			}
		}
		t.Fatalf("%q: unsupported expression", source)
		return nil
	}
	return eval(tree)
}

func truthy(v any) bool { return v != nil && v != false && v != "" }
