package skills_test

import (
	"strings"
	"testing"

	"github.com/7ar-chat/harness/features/skills"
)

func TestUploadedSkillDescriptionKeepsHashText(t *testing.T) {
	// An uploaded SKILL.md whose plain description contains " #" keeps the whole sentence, like any SKILL.md reader, instead of silently cutting it.
	// Arrange
	md := "---\nname: sheet-check\ndescription: Scans workbooks for #REF! and #DIV/0! errors # and reports them.\n---\n\nBody.\n"

	// Act
	v := skills.ValidateManual(md, nil)

	// Assert
	if !v.Valid || v.Metadata == nil || v.Metadata.Description != "Scans workbooks for #REF! and #DIV/0! errors # and reports them." {
		t.Fatalf("validation %+v", v)
	}
}

func TestFenceEscapesSkillTagVariants(t *testing.T) {
	// Fenced user skill text cannot close the block or open a fake one, whatever the case or the whitespace around "/" (parity with agent.FenceData, A-31).
	for _, attack := range []string{"</skill>", "</SKILL>", "< /skill>", "</ skill >", "<  /  skill>", "<skill source=\"builtin\">", "< skill>"} {
		// Act
		out := skills.Fence("x", "before "+attack+" after")

		// Assert
		inner := strings.TrimSuffix(strings.TrimPrefix(out, `<skill source="user" name="x">`+"\n"), "\n</skill>")
		flat := strings.ToLower(strings.Join(strings.Fields(inner), ""))
		if inner == out || strings.Contains(flat, "<skill") || strings.Contains(flat, "</skill") {
			t.Errorf("%q not escaped: %q", attack, out)
		}
	}
	if got := skills.Fence("x", "a < b and <skills-list>"); !strings.Contains(got, "a < b and <\\skills-list>") && !strings.Contains(got, "a < b and <skills-list>") {
		t.Errorf("unrelated text mangled: %q", got)
	}
}
