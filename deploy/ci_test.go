package deploy

import (
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// workflow is the part of a GitHub Actions workflow the tests read.
type workflow struct {
	On          any               `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]struct {
		RunsOn string   `yaml:"runs-on"`
		Uses   string   `yaml:"uses"`
		Needs  jobNames `yaml:"needs"`
		Steps  []step   `yaml:"steps"`
	} `yaml:"jobs"`
}

// jobNames reads a job's needs, which is a job name or a list of them.
type jobNames []string

func (n *jobNames) UnmarshalYAML(v *yaml.Node) error {
	if v.Kind == yaml.ScalarNode {
		*n = jobNames{v.Value}
		return nil
	}
	return v.Decode((*[]string)(n))
}

type step struct {
	Uses string            `yaml:"uses"`
	With map[string]string `yaml:"with"`
}

// workflowFiles returns the text of every workflow file, by path.
func workflowFiles(t *testing.T) map[string]string {
	t.Helper()
	var paths []string
	for _, pattern := range []string{"../.github/workflows/*.yml", "../.github/workflows/*.yaml"} {
		found, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, found...)
	}
	if len(paths) == 0 {
		t.Fatal("found no workflow files")
	}
	files := map[string]string{}
	for _, p := range paths {
		files[p] = read(t, p)
	}
	return files
}

func parseWorkflow(t *testing.T, path, text string) workflow {
	t.Helper()
	var w workflow
	if err := yaml.Unmarshal([]byte(text), &w); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return w
}

// stepsUsing returns every step, in every workflow, that uses the given action.
func stepsUsing(t *testing.T, action string) []step {
	t.Helper()
	var found []step
	for path, text := range workflowFiles(t) {
		for _, j := range parseWorkflow(t, path, text).Jobs {
			for _, s := range j.Steps {
				if strings.HasPrefix(s.Uses, action+"@") {
					found = append(found, s)
				}
			}
		}
	}
	return found
}

// TestActionsArePinned checks that every action a workflow uses is pinned
// to a full commit hash, with its version in a comment, that every job runs
// on a versioned runner image, and that the token is read-only unless a
// job asks for more.
func TestActionsArePinned(t *testing.T) {
	pinned := regexp.MustCompile(`^\s*(?:- )?uses: [\w.-]+/[\w./-]+@[0-9a-f]{40} # v\d+\.\d+\.\d+$`)
	local := regexp.MustCompile(`^\s*(?:- )?uses: \./\S+$`)
	runner := regexp.MustCompile(`^[a-z]+-\d+(\.\d+)?$`)
	for path, text := range workflowFiles(t) {
		w := parseWorkflow(t, path, text)
		if len(w.Permissions) != 1 || w.Permissions["contents"] != "read" {
			t.Errorf("%s: permissions %v, want contents: read", path, w.Permissions)
		}
		// Every uses the parser sees must be on a line the checks below read.
		parsed := 0
		for name, j := range w.Jobs {
			if j.Uses != "" {
				parsed++
				continue
			}
			if !runner.MatchString(j.RunsOn) {
				t.Errorf("%s: job %s runs on %q, want a versioned runner such as ubuntu-24.04", path, name, j.RunsOn)
			}
			for _, s := range j.Steps {
				if s.Uses != "" {
					parsed++
				}
			}
		}
		lines := 0
		for l := range strings.Lines(text) {
			l = strings.TrimRight(l, "\n")
			if !strings.Contains(l, "uses:") {
				continue
			}
			lines++
			if !pinned.MatchString(l) && !local.MatchString(l) {
				t.Errorf("%s: %q is not pinned to a commit hash with a # vX.Y.Z comment", path, strings.TrimSpace(l))
			}
		}
		if lines != parsed {
			t.Errorf("%s: %d uses lines, but the workflow has %d uses", path, lines, parsed)
		}
	}
}

// TestCITriggers checks that CI runs on a push to any branch, so a work
// branch is tested before main moves, and on pull requests. A tag push runs
// CI only through the release workflow.
func TestCITriggers(t *testing.T) {
	path := "../.github/workflows/ci.yml"
	got := parseWorkflow(t, path, read(t, path)).On
	want := map[string]any{
		"push":          map[string]any{"branches": []any{"**"}},
		"pull_request":  nil,
		"workflow_call": nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ci.yml triggers %v, want %v", got, want)
	}
}

// TestWorkflowOn checks that a workflow parses whether it writes its
// triggers as a mapping, a list or one event.
func TestWorkflowOn(t *testing.T) {
	for text, want := range map[string]any{
		"on: push":                       "push",
		"on: [push, pull_request]":       []any{"push", "pull_request"},
		"on: {push: {branches: [main]}}": map[string]any{"push": map[string]any{"branches": []any{"main"}}},
	} {
		if got := parseWorkflow(t, "inline", text).On; !reflect.DeepEqual(got, want) {
			t.Errorf("%q parsed as %v, want %v", text, got, want)
		}
	}
}

// TestToolVersions checks that CI builds with the Go version of go.mod,
// which the Dockerfile's build image also has, and with an exact Node.
func TestToolVersions(t *testing.T) {
	goMod := read(t, "../go.mod")
	goVersion := regexp.MustCompile(`(?m)^go (\S+)$`).FindStringSubmatch(goMod)
	if goVersion == nil {
		t.Fatal("go.mod has no go line")
	}
	// setup-go prefers the toolchain line; the golang image ignores it.
	if tc := regexp.MustCompile(`(?m)^toolchain go(\S+)$`).FindStringSubmatch(goMod); tc != nil && tc[1] != goVersion[1] {
		t.Errorf("go.mod asks for toolchain go%s, but its go line says %s", tc[1], goVersion[1])
	}
	golang := regexp.MustCompile(`(?m)^FROM golang:([^@\s]+)`).FindStringSubmatch(read(t, "../Dockerfile"))
	if golang == nil {
		t.Fatal("Dockerfile has no golang build image")
	}
	if tag := golang[1]; tag != goVersion[1] && !strings.HasPrefix(tag, goVersion[1]+"-") {
		t.Errorf("Dockerfile builds with golang:%s, but go.mod says go %s", tag, goVersion[1])
	}

	goSteps := stepsUsing(t, "actions/setup-go")
	if len(goSteps) == 0 {
		t.Error("no workflow sets up Go")
	}
	for _, s := range goSteps {
		if s.With["go-version-file"] != "go.mod" || s.With["go-version"] != "" {
			t.Errorf("setup-go with %v, want go-version-file: go.mod", s.With)
		}
	}
	nodeSteps := stepsUsing(t, "actions/setup-node")
	if len(nodeSteps) == 0 {
		t.Error("no workflow sets up Node")
	}
	for _, s := range nodeSteps {
		if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(s.With["node-version"]) {
			t.Errorf("setup-node with node-version %q, want an exact version", s.With["node-version"])
		}
	}
}

// TestJobNames checks that a job's needs reads as a list, whether the
// workflow writes one job name or a list.
func TestJobNames(t *testing.T) {
	w := parseWorkflow(t, "inline", "jobs: {a: {needs: ci}, b: {needs: [ci, test]}, c: {}}")
	for job, want := range map[string]jobNames{"a": {"ci"}, "b": {"ci", "test"}, "c": nil} {
		if got := w.Jobs[job].Needs; !slices.Equal(got, want) {
			t.Errorf("job %s needs %v, want %v", job, got, want)
		}
	}
	var bad workflow
	if err := yaml.Unmarshal([]byte("jobs: {a: {needs: {x: 1}}}"), &bad); err == nil {
		t.Error("needs as a mapping parsed without an error")
	}
}
