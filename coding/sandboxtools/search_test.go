package sandboxtools_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/7ar-chat/harness/core/sandbox/sandboxtest"
)

type viewResult struct {
	Path  string `json:"path"`
	Pages []struct {
		Page      int    `json:"page"`
		ImagePath string `json:"imagePath"`
	} `json:"pages"`
	TotalPages int    `json:"totalPages"`
	Note       string `json:"note"`
}

type searchResult struct {
	Matches []struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Text string `json:"text"`
	} `json:"matches"`
	Truncated bool `json:"truncated"`
}

func TestSearchFilesReturnsMatchingLines(t *testing.T) {
	// search_files finds regex matches with path and line number, filtered by glob, case-insensitively when asked, including saved outputs under .work.
	// Arrange
	f := newFixture(t, func(sb *sandboxtest.Sandbox) {
		sb.Put("/workspace/a.py", "import os\nTOTAL = 1\n")
		sb.Put("/workspace/notes.md", "total is 3\n")
		sb.Put("/workspace/.work/tool-output/c1.txt", "line\nTotal: 42\n")
	})

	// Act
	out, err := f.call(context.Background(), "search_files", `{"pattern":"total","ignoreCase":true}`)
	py, _ := f.call(context.Background(), "search_files", `{"pattern":"total","ignoreCase":true,"glob":"*.py"}`)

	// Assert
	var r, p searchResult
	_ = json.Unmarshal([]byte(out), &r)
	_ = json.Unmarshal([]byte(py), &p)
	if err != nil || len(r.Matches) != 3 || r.Truncated {
		t.Fatalf("err %v out %s", err, out)
	}
	if len(p.Matches) != 1 || p.Matches[0].Path != "/workspace/a.py" || p.Matches[0].Line != 2 || p.Matches[0].Text != "TOTAL = 1" {
		t.Fatalf("py %s", py)
	}
}

func TestSearchFilesCapsResults(t *testing.T) {
	// More matches than maxResults are cut and flagged truncated.
	// Arrange
	f := newFixture(t, func(sb *sandboxtest.Sandbox) { sb.Put("/workspace/log.txt", strings.Repeat("error x\n", 50)) })

	// Act
	out, err := f.call(context.Background(), "search_files", `{"pattern":"error","maxResults":10}`)

	// Assert
	var r searchResult
	_ = json.Unmarshal([]byte(out), &r)
	if err != nil || len(r.Matches) != 10 || !r.Truncated {
		t.Fatalf("err %v out %s", err, out)
	}
}

func TestSearchFilesReportsAnInvalidPattern(t *testing.T) {
	// An invalid regular expression is a tool error with the parser's message.
	// Arrange
	f := newFixture(t, func(sb *sandboxtest.Sandbox) { sb.Put("/workspace/a.txt", "x") })

	// Act
	_, err := f.call(context.Background(), "search_files", `{"pattern":"("}`)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "regex parse error") {
		t.Fatalf("err %v", err)
	}
}

func TestSearchFilesFallbackWorksWithoutRipgrep(t *testing.T) {
	// In a real shell without ripgrep (Python fallback), search_files finds the same matches with line numbers and skips .git.
	// Arrange
	requirePython3(t)
	requireGNUTools(t) // write_file places the file with realpath -m and mv -T
	f, hb := newHostFixture(t, map[string]string{"HARNESS_SEARCH_ENGINE": "python"})
	if _, err := f.call(context.Background(), "write_file", `{"path":"data/q3.csv","content":"region,amount\nNorth,120\nSouth,80\n"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.call(context.Background(), "write_file", `{"path":".git/config","content":"North,1\n"}`); err != nil {
		t.Fatal(err)
	}

	// Act
	out, err := f.call(context.Background(), "search_files", `{"pattern":"^(North|South),"}`)

	// Assert
	var r searchResult
	_ = json.Unmarshal([]byte(out), &r)
	if err != nil || len(r.Matches) != 2 || r.Matches[0].Path != "/workspace/data/q3.csv" || r.Matches[0].Line != 2 || r.Matches[1].Text != "South,80" {
		t.Fatalf("err %v out %s", err, out)
	}
	if hb.Created()[0].Commands() == 0 {
		t.Fatal("no command ran")
	}
}
