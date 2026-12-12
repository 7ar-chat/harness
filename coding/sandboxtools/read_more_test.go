package sandboxtools_test

import (
	"context"
	"strings"
	"testing"

	"github.com/7ar-chat/harness/core/sandbox/sandboxtest"
)

func TestReadFileOfAnEmptyFileSaysSoInsteadOfReturningNothing(t *testing.T) {
	// Arrange
	f := newFixture(t, func(sb *sandboxtest.Sandbox) { sb.Put("/workspace/e.txt", "") })

	// Act
	out, err := f.call(context.Background(), "read_file", `{"path":"e.txt"}`)

	// Assert
	if err != nil || out != "[/workspace/e.txt is empty]" {
		t.Fatalf("err %v out %q", err, out)
	}
}

func TestReadFileBoundaryOffsets(t *testing.T) {
	// Arrange: three lines, with a trailing newline that is not a fourth line.
	f := newFixture(t, func(sb *sandboxtest.Sandbox) { sb.Put("/workspace/a.txt", "one\ntwo\nthree\n") })
	read := func(args string) (string, error) { return f.call(context.Background(), "read_file", args) }

	// Act
	last, errLast := read(`{"path":"a.txt","offset":3}`)
	_, past := read(`{"path":"a.txt","offset":4}`)
	negative, errNeg := read(`{"path":"a.txt","offset":-5,"limit":1}`)
	zeroLimit, errZero := read(`{"path":"a.txt","offset":2,"limit":-1}`)
	exact, errExact := read(`{"path":"a.txt","offset":2,"limit":2}`)

	// Assert
	if errLast != nil || last != "     3\tthree\n" {
		t.Errorf("last line: %q %v", last, errLast)
	}
	if past == nil || !strings.Contains(past.Error(), "offset 4 is past the end of /workspace/a.txt (3 lines)") {
		t.Errorf("past the end: %v", past)
	}
	if errNeg != nil || negative != "     1\tone\n[Showing lines 1-1 of 3. Use offset=2 to read more.]\n" {
		t.Errorf("negative offset: %q %v", negative, errNeg)
	}
	if errZero != nil || zeroLimit != "     2\ttwo\n     3\tthree\n" {
		t.Errorf("non-positive limit means the default: %q %v", zeroLimit, errZero)
	}
	if errExact != nil || exact != "     2\ttwo\n     3\tthree\n" {
		t.Errorf("a page ending on the last line has no footer: %q %v", exact, errExact)
	}
}

func TestReadFileCutsOverlongLinesOnARuneBoundary(t *testing.T) {
	// Arrange
	f := newFixture(t, func(sb *sandboxtest.Sandbox) { sb.Put("/workspace/w.txt", strings.Repeat("é", 1500)+"\nshort\n") })

	// Act
	out, err := f.call(context.Background(), "read_file", `{"path":"w.txt"}`)

	// Assert
	line, _, _ := strings.Cut(out, "\n")
	if err != nil || !strings.HasSuffix(line, " [line truncated]") || strings.ContainsRune(line, '\uFFFD') ||
		strings.Count(line, "é") != 1000 || !strings.Contains(out, "     2\tshort\n") {
		t.Fatalf("err %v line has %d é", err, strings.Count(line, "é"))
	}
}

func TestReadFileBinaryDetectionLooksOnlyAtTheStart(t *testing.T) {
	// Arrange: a NUL after the first 8 KiB does not make a text file binary; one inside the first 8 KiB does.
	f := newFixture(t, func(sb *sandboxtest.Sandbox) {
		sb.Put("/workspace/late.txt", strings.Repeat("a", 9000)+"\x00tail")
		sb.Put("/workspace/early.txt", strings.Repeat("a", 8191)+"\x00"+"tail")
	})

	// Act
	late, lateErr := f.call(context.Background(), "read_file", `{"path":"late.txt"}`)
	_, earlyErr := f.call(context.Background(), "read_file", `{"path":"early.txt"}`)

	// Assert
	if lateErr != nil || !strings.HasPrefix(late, "     1\taaaa") {
		t.Errorf("late NUL: %v", lateErr)
	}
	if earlyErr == nil || !strings.Contains(earlyErr.Error(), "looks like a binary file (8196 bytes)") {
		t.Errorf("early NUL: %v", earlyErr)
	}
}

func TestReadFileOfAPartiallyReadFileDoesNotUnlockEditing(t *testing.T) {
	// Arrange: over the 5 MiB cap, so the model has seen only the start.
	f := newFixture(t, func(sb *sandboxtest.Sandbox) { sb.Put("/workspace/huge.txt", strings.Repeat("0123456789\n", 600000)) })
	_, _ = f.call(context.Background(), "read_file", `{"path":"huge.txt","limit":1}`)

	// Act
	_, err := f.call(context.Background(), "edit_file", `{"path":"huge.txt","oldText":"0123456789","newText":"x"}`)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "too large to edit") {
		t.Fatalf("err %v", err)
	}
}

func TestReadFileOfImagesReportsMissingAndOversizedFiles(t *testing.T) {
	// Arrange
	f := newFixture(t, func(sb *sandboxtest.Sandbox) { sb.Put("/workspace/big.png", strings.Repeat("x", 5<<20+1)) })
	rec := &recorder{vision: true}

	// Act
	_, missing := f.call(withRec(rec), "read_file", `{"path":"nope.jpg"}`)
	_, big := f.call(withRec(rec), "read_file", `{"path":"big.png"}`)

	// Assert
	if missing == nil || !strings.Contains(missing.Error(), "/workspace/nope.jpg: no such file or directory") {
		t.Errorf("missing: %v", missing)
	}
	if big == nil || !strings.Contains(big.Error(), "images over 5 MiB cannot be shown") || len(rec.images) != 0 {
		t.Errorf("big: %v (images %d)", big, len(rec.images))
	}
}

func TestReadFileNeedsAPath(t *testing.T) {
	// Arrange
	f := newFixture(t, nil)

	// Act
	_, blank := f.call(context.Background(), "read_file", `{"path":" "}`)

	// Assert
	if blank == nil || !strings.Contains(blank.Error(), "path is required") {
		t.Errorf("blank: %v", blank)
	}
}
