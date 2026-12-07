// Package deploy holds the deployment files; its test checks them against
// the code, since a typo there would only show up on a real host.
package deploy

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestSettingNamesExist checks that every BECLIP_ variable the documents,
// the compose file and the e2e scripts mention is one the configuration
// reads.
func TestSettingNamesExist(t *testing.T) {
	known := map[string]bool{}
	for _, m := range regexp.MustCompile(`"(BECLIP_[A-Z0-9_]+)"`).FindAllStringSubmatch(read(t, "../internal/config/config.go"), -1) {
		known[m[1]] = true
	}
	if len(known) < 10 {
		t.Fatalf("found only %d settings in config.go", len(known))
	}
	// Names the compose file and the e2e script define, not the app.
	composeOnly := []string{"BECLIP_IMAGE", "BECLIP_BIND", "BECLIP_PORT", "BECLIP_E2E_PORT", "BECLIP_URL"}
	for _, file := range append([]string{"deploy/compose.yaml", "e2e/run.sh", "e2e/image-check.sh"}, docs...) {
		for _, name := range regexp.MustCompile(`BECLIP_[A-Z0-9_]+`).FindAllString(read(t, "../"+file), -1) {
			if !known[name] && !slices.Contains(composeOnly, name) {
				t.Errorf("%s mentions %s, which the configuration doesn't read", file, name)
			}
		}
	}
}

// TestComposeEnvironment checks that compose passes every setting the
// configuration reads, each from the variable of the same name.
func TestComposeEnvironment(t *testing.T) {
	compose := read(t, "compose.yaml")
	passed := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s+(BECLIP_[A-Z0-9_]+): (.*)$`).FindAllStringSubmatch(compose, -1) {
		name, value := m[1], m[2]
		passed[name] = true
		if from := regexp.MustCompile(`^\$\{(BECLIP_[A-Z0-9_]+)`).FindStringSubmatch(value); from != nil && from[1] != name {
			t.Errorf("compose.yaml sets %s from ${%s}", name, from[1])
		}
	}
	for _, m := range regexp.MustCompile(`"(BECLIP_[A-Z0-9_]+)"`).FindAllStringSubmatch(read(t, "../internal/config/config.go"), -1) {
		if !passed[m[1]] {
			t.Errorf("compose.yaml does not pass %s", m[1])
		}
	}
}

// imageRef matches an image reference such as name:tag or
// registry/name:tag@sha256:digest.
var imageRef = regexp.MustCompile(`\b([a-z][a-z0-9.-]*(?:/[a-z0-9._-]+)*):([A-Za-z0-9][A-Za-z0-9._-]*)(@sha256:[0-9a-f]{64})?`)

// TestImagesArePinned checks that every image the Dockerfiles and the e2e
// scripts use is pinned to a tag and a digest. The image the e2e script
// builds itself (beclip:e2e) is the only exception.
func TestImagesArePinned(t *testing.T) {
	var refs [][]string
	for _, file := range []string{"../Dockerfile", "../Dockerfile.release"} {
		for _, m := range regexp.MustCompile(`(?m)^FROM (\S+)`).FindAllStringSubmatch(read(t, file), -1) {
			refs = append(refs, imageRef.FindStringSubmatch(m[1]))
		}
	}
	for _, file := range []string{"../e2e/run.sh", "../e2e/image-check.sh"} {
		text := read(t, file)
		for _, loc := range imageRef.FindAllStringSubmatchIndex(text, -1) {
			// Paths and variables such as /data:uid or $port:8080 aren't images.
			if loc[0] > 0 && strings.ContainsRune("$/", rune(text[loc[0]-1])) {
				continue
			}
			m := make([]string, len(loc)/2)
			for i := range m {
				if loc[2*i] >= 0 {
					m[i] = text[loc[2*i]:loc[2*i+1]]
				}
			}
			if m[1] != "beclip" {
				refs = append(refs, m)
			}
		}
	}
	if len(refs) != 6 {
		t.Fatalf("found %d image references, want 6: %v", len(refs), refs)
	}
	for _, m := range refs {
		if m == nil || m[3] == "" {
			t.Errorf("image %v is not pinned to a digest", m)
		}
	}
	if strings.Contains(read(t, "compose.yaml"), ":latest") {
		t.Error("compose.yaml uses a :latest image")
	}
}

// TestComposeMatchesTheImage checks the container contract: the port, the
// data and key paths, and the read-only root filesystem.
func TestComposeMatchesTheImage(t *testing.T) {
	lines := func(text string) map[string]bool {
		set := map[string]bool{}
		for l := range strings.Lines(text) {
			set[strings.TrimSpace(l)] = true
		}
		return set
	}
	c := lines(read(t, "compose.yaml"))
	for _, want := range []string{
		`BECLIP_LISTEN: ":8080"`, `- "${BECLIP_BIND:-0.0.0.0}:${BECLIP_PORT:-8080}:8080"`,
		"BECLIP_DATA_DIR: /data", "- ./data:/data",
		"BECLIP_KEY_FILE: /run/secrets/beclip_key", "file: ./beclip_key",
		"read_only: true",
	} {
		if !c[want] && !c["- "+want] {
			t.Errorf("compose.yaml lacks the line %q", want)
		}
	}
	d := lines(read(t, "../Dockerfile"))
	for _, want := range []string{"EXPOSE 8080", "USER 65532:65532", `ENTRYPOINT ["/beclip"]`, `CMD ["serve"]`} {
		if !d[want] {
			t.Errorf("Dockerfile lacks the line %q", want)
		}
	}
}
