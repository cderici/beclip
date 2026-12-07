package deploy

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// goreleaserConfig is the part of .goreleaser.yaml the tests read.
type goreleaserConfig struct {
	Before struct {
		Hooks []string `yaml:"hooks"`
	} `yaml:"before"`
	Builds []struct {
		Main    string   `yaml:"main"`
		Binary  string   `yaml:"binary"`
		Env     []string `yaml:"env"`
		Flags   []string `yaml:"flags"`
		Ldflags []string `yaml:"ldflags"`
		Goos    []string `yaml:"goos"`
		Goarch  []string `yaml:"goarch"`
	} `yaml:"builds"`
	Archives []struct {
		Files []archiveFile `yaml:"files"`
	} `yaml:"archives"`
	Dockers []struct {
		Images     []string `yaml:"images"`
		Dockerfile string   `yaml:"dockerfile"`
		Tags       []string `yaml:"tags"`
		Platforms  []string `yaml:"platforms"`
		Sbom       string   `yaml:"sbom"`
		ExtraFiles []string `yaml:"extra_files"`
	} `yaml:"dockers_v2"`
}

// archiveFile is an entry of an archive's files: a glob, or a glob with
// where it goes in the archive.
type archiveFile struct {
	Src         string `yaml:"src"`
	Dst         string `yaml:"dst"`
	StripParent bool   `yaml:"strip_parent"`
}

func (f *archiveFile) UnmarshalYAML(v *yaml.Node) error {
	if v.Kind == yaml.ScalarNode {
		*f = archiveFile{Src: v.Value}
		return nil
	}
	type plain archiveFile
	return v.Decode((*plain)(f))
}

func goreleaser(t *testing.T) goreleaserConfig {
	t.Helper()
	var c goreleaserConfig
	if err := yaml.Unmarshal([]byte(read(t, "../.goreleaser.yaml")), &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Builds) != 1 || len(c.Dockers) != 1 {
		t.Fatalf("want one build and one image, got %d and %d", len(c.Builds), len(c.Dockers))
	}
	return c
}

// releaseImage is the image name the release publishes.
const releaseImage = "ghcr.io/cderici/beclip"

// TestReleaseBuildMatchesMakefile checks that goreleaser builds the binary
// the way "make build" does, after building the page bundles it embeds.
func TestReleaseBuildMatchesMakefile(t *testing.T) {
	recipe := regexp.MustCompile(`(?m)^build:.*\n\t(.+)$`).FindStringSubmatch(read(t, "../Makefile"))
	if recipe == nil {
		t.Fatal("Makefile has no build recipe")
	}
	// For example: CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o beclip ./cmd/beclip
	m := regexp.MustCompile(`^((?:\w+=\S+ )*)go build ((?:-\S+ )*)-ldflags="([^"]*)" -o (\S+) (\S+)$`).FindStringSubmatch(recipe[1])
	if m == nil {
		t.Fatalf("unexpected build recipe %q", recipe[1])
	}
	env, flags, ldflags, binary, pkg := strings.Fields(m[1]), strings.Fields(m[2]), m[3], m[4], m[5]

	c := goreleaser(t)
	b := c.Builds[0]
	if !slices.Equal(b.Env, env) || !slices.Equal(b.Flags, flags) || !slices.Equal(b.Ldflags, []string{ldflags}) ||
		b.Binary != binary || b.Main != pkg {
		t.Errorf("goreleaser builds with env %v, flags %v, ldflags %v, binary %q, main %q; the Makefile with %v, %v, %q, %q, %q",
			b.Env, b.Flags, b.Ldflags, b.Binary, b.Main, env, flags, ldflags, binary, pkg)
	}
	if !slices.Contains(c.Before.Hooks, "make web") {
		t.Errorf("goreleaser's before hooks %v don't build the page bundles (make web)", c.Before.Hooks)
	}
	for _, p := range c.Dockers[0].Platforms {
		goos, arch, _ := strings.Cut(p, "/")
		if !slices.Contains(b.Goos, goos) || !slices.Contains(b.Goarch, arch) {
			t.Errorf("the image platform %s has no binary (goos %v, goarch %v)", p, b.Goos, b.Goarch)
		}
	}
}

// TestReleaseImageMatchesDockerfile checks that the release image, made
// from the binary goreleaser built, is the image Dockerfile builds: the
// same base, user, port, entrypoint and command. With no RUN, building it
// for another platform needs no emulation.
func TestReleaseImageMatchesDockerfile(t *testing.T) {
	c := goreleaser(t)
	if c.Dockers[0].Dockerfile != "Dockerfile.release" {
		t.Fatalf("goreleaser builds the image from %q", c.Dockers[0].Dockerfile)
	}
	lastStage := func(text string) []string {
		lines := strings.Split(strings.TrimSpace(text), "\n")
		from := -1
		for i, l := range lines {
			if strings.HasPrefix(l, "FROM ") {
				from = i
			}
		}
		if from < 0 {
			t.Fatal("no FROM line")
		}
		return lines[from:]
	}
	release := read(t, "../Dockerfile.release")
	if n := strings.Count("\n"+release, "\nFROM "); n != 1 {
		t.Errorf("Dockerfile.release has %d FROM lines, want 1", n)
	}
	if regexp.MustCompile(`(?m)^RUN\b`).MatchString(release) {
		t.Error("Dockerfile.release runs a command")
	}
	// Every instruction except COPY and ARG, which bring the files in.
	keep := func(lines []string) []string {
		var kept []string
		for _, l := range lines {
			if l != "" && !strings.HasPrefix(l, "#") && !regexp.MustCompile(`^(COPY|ARG) `).MatchString(l) {
				kept = append(kept, l)
			}
		}
		return kept
	}
	want, got := keep(lastStage(read(t, "../Dockerfile"))), keep(lastStage(release))
	if len(want) != 5 || !slices.Equal(got, want) {
		t.Errorf("Dockerfile.release has\n%s\nwant Dockerfile's\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	copyLine := "COPY $TARGETPLATFORM/" + c.Builds[0].Binary + " /beclip"
	if !slices.Contains(strings.Split(release, "\n"), copyLine) {
		t.Errorf("Dockerfile.release lacks %q", copyLine)
	}
}

// TestReleaseShipsLicenses checks that the archives carry the README and
// BeClip's license, that the image carries BeClip's license, and that both
// carry the license of the fonts the binary embeds, in a licenses folder.
func TestReleaseShipsLicenses(t *testing.T) {
	const glob = "web/fonts/OFL-*.txt"
	if found, _ := filepath.Glob("../" + glob); len(found) == 0 {
		t.Fatalf("%s matches no file", glob)
	}
	c := goreleaser(t)
	want := archiveFile{Src: glob, Dst: "licenses", StripParent: true}
	if len(c.Archives) != 1 {
		t.Fatalf("want one archive, got %d", len(c.Archives))
	}
	for _, f := range []archiveFile{{Src: "README*"}, {Src: "LICENSE*"}, want} {
		if !slices.Contains(c.Archives[0].Files, f) {
			t.Errorf("the archives lack %+v", f)
		}
	}
	for _, f := range []string{"web/fonts", "LICENSE"} {
		if !slices.Contains(c.Dockers[0].ExtraFiles, f) {
			t.Errorf("the image's extra files %v lack %s", c.Dockers[0].ExtraFiles, f)
		}
	}
	release := strings.Split(read(t, "../Dockerfile.release"), "\n")
	for _, line := range []string{"COPY LICENSE /licenses/", "COPY " + glob + " /licenses/"} {
		if !slices.Contains(release, line) {
			t.Errorf("Dockerfile.release lacks %q", line)
		}
	}
}

// TestReleaseIsPinned checks that each release has its own fixed image tag
// and that every tool the release workflow runs is pinned.
func TestReleaseIsPinned(t *testing.T) {
	d := goreleaser(t).Dockers[0]
	if !slices.Equal(d.Images, []string{releaseImage}) {
		t.Errorf("images %v, want [%s]", d.Images, releaseImage)
	}
	if len(d.Tags) == 0 {
		t.Error("the image has no tags")
	}
	for _, tag := range d.Tags {
		if !strings.Contains(strings.ReplaceAll(tag, " ", ""), "{{.Version}}") || strings.Contains(tag, "latest") {
			t.Errorf("image tag %q, want one that names the version", tag)
		}
	}
	// The SBOM generator runs as an image on a floating tag.
	if d.Sbom != "false" {
		t.Errorf("sbom is %q, want false", d.Sbom)
	}

	steps := stepsUsing(t, "goreleaser/goreleaser-action")
	if len(steps) == 0 {
		t.Error("no workflow runs goreleaser")
	}
	for _, s := range steps {
		if !regexp.MustCompile(`^v\d+\.\d+\.\d+$`).MatchString(s.With["version"]) {
			t.Errorf("goreleaser-action with version %q, want an exact vX.Y.Z", s.With["version"])
		}
	}
	steps = stepsUsing(t, "docker/setup-buildx-action")
	if len(steps) == 0 {
		t.Error("no workflow sets up buildx")
	}
	for _, s := range steps {
		if !regexp.MustCompile(`^image=moby/buildkit:v\d+\.\d+\.\d+@sha256:[0-9a-f]{64}$`).MatchString(s.With["driver-opts"]) {
			t.Errorf("setup-buildx-action with driver-opts %q, want a BuildKit image pinned to a digest", s.With["driver-opts"])
		}
	}
}

// TestReleaseRunsAfterCI checks that the release job waits for the CI
// workflow, so a tag on a failing commit publishes nothing.
func TestReleaseRunsAfterCI(t *testing.T) {
	path := "../.github/workflows/release.yml"
	w := parseWorkflow(t, path, read(t, path))
	var ci string
	for name, j := range w.Jobs {
		if j.Uses == "./.github/workflows/ci.yml" {
			ci = name
		}
	}
	if ci == "" {
		t.Fatal("release.yml doesn't run ci.yml")
	}
	for name, j := range w.Jobs {
		if name != ci && !slices.Contains(j.Needs, ci) {
			t.Errorf("job %s doesn't wait for %s", name, ci)
		}
	}
}

// TestImageNameInGuides checks that the guides name the image the release
// publishes.
func TestImageNameInGuides(t *testing.T) {
	for _, doc := range []string{"README.md", "deploy/README.md"} {
		names := regexp.MustCompile(`ghcr\.io/[\w./-]+`).FindAllString(read(t, "../"+doc), -1)
		if len(names) == 0 {
			t.Errorf("%s doesn't name the published image", doc)
		}
		for _, n := range names {
			if n != releaseImage {
				t.Errorf("%s names the image %s, want %s", doc, n, releaseImage)
			}
		}
	}
}
