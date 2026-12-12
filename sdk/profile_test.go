//go:build unix

package harness_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/7ar-chat/harness/sdk"
)

func toolNames(o fixedOverhead) string {
	var n []string
	for _, i := range o.Tools {
		n = append(n, i.Name)
	}
	return strings.Join(n, ",")
}

func TestTheCodingProfileOffersTheShellReadAndEdit(t *testing.T) {
	// Arrange / Act
	o := measure(t, map[string]string{"AGENT_PROFILE": "coding"})

	// Assert
	if got, want := toolNames(o), "execute_command,job_output,job_kill,read_file,edit_file"; got != want {
		t.Fatalf("coding tools = %s\nwant %s", got, want)
	}
}

func TestCodingToolsAndPromptAreByteStableAcrossBuilds(t *testing.T) {
	// Arrange / Act
	a, b := measure(t, nil), measure(t, nil)

	// Assert
	ja, _ := json.Marshal(a.Tools)
	jb, _ := json.Marshal(b.Tools)
	if string(ja) != string(jb) {
		t.Fatal("two builds of the coding tool list differ")
	}
	if a.System != b.System {
		t.Fatal("two builds of the coding system prompt differ")
	}
}

func TestAComposedFeatureOffersItsToolsAndItsPromptSection(t *testing.T) {
	// Arrange / Act
	o := measure(t, nil, harness.Plan(), harness.Artifacts(), harness.Memory())

	// Assert
	names := "," + toolNames(o) + ","
	for _, n := range []string{"update_plan", "ask_user", "publish_artifact", "memory_search", "memory_create"} {
		if !strings.Contains(names, ","+n+",") {
			t.Errorf("missing %s in %s", n, names)
		}
	}
	if !strings.Contains(o.System, "<memory>") {
		t.Error("the memory policy is missing from the prompt")
	}
}

func TestAgentToolsOverridesTheProfileDefault(t *testing.T) {
	cases := []struct {
		name   string
		spec   string
		has    []string
		hasNot []string
	}{
		{"adds a sandbox tool", "+write_file", []string{"write_file", "read_file"}, []string{"list_files"}},
		{"removes tools", "-job_kill,-ask_user", []string{"update_plan", "job_output"}, []string{"job_kill", "ask_user"}},
		{"a bare list replaces the sandbox tools", "read_file,edit_file", []string{"read_file", "edit_file", "update_plan"}, []string{"execute_command"}},
		{"removes a group", "-memory", []string{"update_plan"}, []string{"memory_search", "memory_create"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Act
			o := measure(t, map[string]string{"AGENT_TOOLS": c.spec}, harness.Plan(), harness.Memory())

			// Assert
			names := "," + toolNames(o) + ","
			for _, n := range c.has {
				if !strings.Contains(names, ","+n+",") {
					t.Errorf("missing %s in %s", n, names)
				}
			}
			for _, n := range c.hasNot {
				if strings.Contains(names, ","+n+",") {
					t.Errorf("unexpected %s in %s", n, names)
				}
			}
			if c.spec == "-memory" && strings.Contains(o.System, "<memory>") {
				t.Error("-memory keeps the memory policy")
			}
		})
	}
}
