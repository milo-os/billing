// SPDX-License-Identifier: AGPL-3.0-only

package mcpserver

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"go.miloapis.com/billing/internal/mcpserver/agentdocs"
)

const capabilityDir = "../../config/milo/assistant-capability"

type agentConfiguration struct {
	Spec struct {
		Version   string `json:"version"`
		Knowledge struct {
			Sources []struct {
				URL string `json:"url"`
			} `json:"sources"`
		} `json:"knowledge"`
		Tools struct {
			MCPServers []struct {
				Endpoint     string `json:"endpoint"`
				ToolSelector struct {
					Include []string `json:"include"`
				} `json:"toolSelector"`
			} `json:"mcpServers"`
		} `json:"tools"`
		Skills []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"skills"`
		Authority struct {
			Reads []struct {
				GVK struct {
					Kind string `json:"kind"`
				} `json:"gvk"`
			} `json:"reads"`
		} `json:"authority"`
	} `json:"spec"`
}

// newestConfiguration is the catalog entry the assistant uses: the
// ServiceAgentConfiguration with the highest version.
func newestConfiguration(t *testing.T) agentConfiguration {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(capabilityDir, "service-agent-configuration*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no ServiceAgentConfiguration in %s: %v", capabilityDir, err)
	}
	var newest agentConfiguration
	best := -1
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var c agentConfiguration
		if err := yaml.Unmarshal(data, &c); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		n, err := strconv.Atoi(strings.TrimPrefix(c.Spec.Version, "v"))
		if err != nil {
			t.Fatalf("%s: version %q", file, c.Spec.Version)
		}
		if n > best {
			best, newest = n, c
		}
	}
	return newest
}

// A tool the server offers but the catalog doesn't approve never reaches the
// assistant, and a skill the catalog names but the server doesn't serve is a
// dead link. Both are easy to miss when adding one.
func TestNewestCapabilityMatchesTheServer(t *testing.T) {
	c := newestConfiguration(t)

	if len(c.Spec.Tools.MCPServers) != 1 {
		t.Fatalf("mcpServers = %+v", c.Spec.Tools.MCPServers)
	}
	approved := append([]string{}, c.Spec.Tools.MCPServers[0].ToolSelector.Include...)
	offered := append([]string{}, Tools...)
	sort.Strings(approved)
	sort.Strings(offered)
	if strings.Join(approved, ",") != strings.Join(offered, ",") {
		t.Errorf("%s approves %v, but the server offers %v", c.Spec.Version, approved, offered)
	}

	entries, err := fs.ReadDir(agentdocs.FS, agentdocs.SkillsDir)
	if err != nil {
		t.Fatal(err)
	}
	served := map[string]bool{}
	for _, e := range entries {
		served[strings.TrimSuffix(e.Name(), ".md")] = true
	}
	listed := map[string]bool{}
	for _, s := range c.Spec.Skills {
		listed[s.Name] = true
		if !served[s.Name] || path.Base(s.Source) != s.Name+".md" || !strings.Contains(s.Source, runbookPrefix) {
			t.Errorf("skill %s points at %s, which the server doesn't serve", s.Name, s.Source)
		}
	}
	for name := range served {
		if !listed[name] {
			t.Errorf("skill %s is served but %s doesn't list it", name, c.Spec.Version)
		}
	}

	// Customers can't read BillingEntitlements, so no tool may depend on them.
	for _, r := range c.Spec.Authority.Reads {
		if r.GVK.Kind == "BillingEntitlement" {
			t.Errorf("%s still reads BillingEntitlement", c.Spec.Version)
		}
	}
}

// The assistant refuses to send a caller's token over plain HTTP, so one
// http:// URL here quietly takes every tool away.
func TestNewestCapabilityOnlyUsesHTTPS(t *testing.T) {
	c := newestConfiguration(t)
	var urls []string
	for _, source := range c.Spec.Knowledge.Sources {
		urls = append(urls, source.URL)
	}
	for _, server := range c.Spec.Tools.MCPServers {
		urls = append(urls, server.Endpoint)
	}
	for _, skill := range c.Spec.Skills {
		urls = append(urls, skill.Source)
	}
	if len(urls) < 3 {
		t.Fatalf("found only %d URLs in the newest capability; the test no longer reads it right", len(urls))
	}
	for _, u := range urls {
		if !strings.HasPrefix(u, "https://") {
			t.Errorf("%q is not an https URL", u)
		}
	}
}
