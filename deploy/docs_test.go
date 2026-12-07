package deploy

import (
	"os"
	"path"
	"regexp"
	"strings"
	"testing"
)

// docs are the documents whose links TestLinksResolve checks, from the
// repository root.
var docs = []string{"README.md", "SECURITY.md", "docs/threat-model.md", "deploy/README.md"}

var (
	mdLink  = regexp.MustCompile(`\]\(([^)\s]+)\)|(?:src|href)="([^"]+)"`)
	bareURL = regexp.MustCompile(`https?://[^\s<>()\[\]"'` + "`" + `]+`)
	// A file of this repository at some ref, on GitHub; group 1 is its path.
	repoFile = regexp.MustCompile(`^https://(?:github\.com/cderici/beclip/(?:blob|tree)|raw\.githubusercontent\.com/cderici/beclip)/[^/]+/(.+)$`)
)

// TestLinksResolve checks that every link or image to a file of this
// repository names a file or folder that exists: relative links, and links
// to the repository's files on GitHub at any ref.
func TestLinksResolve(t *testing.T) {
	checked := 0
	for _, doc := range docs {
		text := read(t, "../"+doc)
		targets := bareURL.FindAllString(text, -1)
		for _, m := range mdLink.FindAllStringSubmatch(text, -1) {
			targets = append(targets, m[1]+m[2])
		}
		for _, target := range targets {
			target = strings.TrimRight(target, ".,;:")
			var file string
			if m := repoFile.FindStringSubmatch(target); m != nil {
				file = m[1]
			} else if strings.Contains(target, "://") || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "mailto:") {
				continue
			} else {
				file = path.Join(path.Dir(doc), target)
			}
			file, _, _ = strings.Cut(file, "#")
			checked++
			if _, err := os.Stat("../" + file); err != nil {
				t.Errorf("%s links to %s, which doesn't exist", doc, target)
			}
		}
	}
	if checked == 0 {
		t.Error("the documents have no links to files of this repository")
	}
}
