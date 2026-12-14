// SPDX-License-Identifier: AGPL-3.0-only

package claudeplugin_test

// Repository guards for the milo-billing Claude Code plugin in claude-plugin/.
// The marketplace (datum-cloud/claude-code-plugins) lists that folder from this
// repository's default branch and only fetches it at install, so nothing else
// checks it before it reaches customers.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

const pluginDir = "../../claude-plugin"

// The name the marketplace entry installs the plugin by. A published plugin's
// name never changes: installs fail when it differs from the entry's.
const pluginName = "milo-billing"

// The `datumctl billing` subcommands a skill may tell Claude to run. Add a
// command here when cmd/milo-billing gains it, so a skill can't name one that
// doesn't exist.
var billingCommands = map[string]bool{
	"usage":           true,
	"meters":          true,
	"account":         true,
	"invoices":        true,
	"payment-methods": true,
	"prices":          true,
	"estimate":        true,
	"credits":         true,
}

// The questions the plugin exists to answer. Removing one of these skills is
// a breaking change for the people who rely on it.
var requiredSkills = []string{
	"explain-spend",
	"usage-spike",
	"billing-problems",
	"invoices",
	"contract",
	"prices-and-credits",
}

var (
	semver         = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	billingCommand = regexp.MustCompile("datumctl billing ([a-z][a-z-]*)")
)

type manifest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
	Repository  string `json:"repository"`
}

type frontmatter struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

func TestManifest(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(pluginDir, ".claude-plugin", "plugin.json"))
	if err != nil {
		t.Fatalf("read plugin.json: %v", err)
	}
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("plugin.json is not valid JSON: %v", err)
	}
	if m.Name != pluginName {
		t.Errorf("name = %q, want %q: the marketplace installs it by that name", m.Name, pluginName)
	}
	if strings.TrimSpace(m.Description) == "" {
		t.Error("description is empty")
	}
	if !semver.MatchString(m.Version) {
		t.Errorf("version = %q, want MAJOR.MINOR.PATCH: users only get an update when it changes", m.Version)
	}
	if m.Repository != "https://github.com/milo-os/billing" {
		t.Errorf("repository = %q, want this repository", m.Repository)
	}
}

func TestSkills(t *testing.T) {
	skills := readSkills(t)

	for _, name := range requiredSkills {
		if _, ok := skills[name]; !ok {
			t.Errorf("skill %q is missing from %s/skills", name, pluginDir)
		}
	}

	readme, err := os.ReadFile(filepath.Join(pluginDir, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}

	for dir, body := range skills {
		parts := strings.SplitN(body, "---\n", 3)
		if len(parts) != 3 || parts[0] != "" {
			t.Errorf("skill %s: SKILL.md must start with YAML frontmatter", dir)
			continue
		}
		var fm frontmatter
		if err := yaml.Unmarshal([]byte(parts[1]), &fm); err != nil {
			t.Errorf("skill %s: invalid frontmatter: %v", dir, err)
			continue
		}
		if fm.Name != dir {
			t.Errorf("skill %s: frontmatter name = %q, want the folder's name", dir, fm.Name)
		}
		// Claude chooses a skill from its description alone, so it has to
		// say when to use it.
		if !strings.HasPrefix(fm.Description, "Use when ") {
			t.Errorf("skill %s: description must start with \"Use when \", got %q", dir, fm.Description)
		}
		if strings.TrimSpace(parts[2]) == "" {
			t.Errorf("skill %s: SKILL.md has no instructions", dir)
		}
		for _, m := range billingCommand.FindAllStringSubmatch(body, -1) {
			if !billingCommands[m[1]] {
				t.Errorf("skill %s names `datumctl billing %s`, which isn't a known command", dir, m[1])
			}
		}
		if !strings.Contains(string(readme), "`"+dir+"`") {
			t.Errorf("skill %s isn't listed in %s/README.md", dir, pluginDir)
		}
	}
}

// readSkills returns each skill's SKILL.md by folder name.
func readSkills(t *testing.T) map[string]string {
	t.Helper()
	root := filepath.Join(pluginDir, "skills")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read skills: %v", err)
	}
	skills := map[string]string{}
	for _, e := range entries {
		if !e.IsDir() {
			t.Errorf("%s/%s: only skill folders belong in skills", root, e.Name())
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, e.Name(), "SKILL.md"))
		if err != nil {
			t.Errorf("skill %s has no SKILL.md: %v", e.Name(), err)
			continue
		}
		skills[e.Name()] = string(b)
	}
	return skills
}
