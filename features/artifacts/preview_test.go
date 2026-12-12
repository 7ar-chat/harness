package artifacts_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/7ar-chat/harness/core/sandbox"
	"github.com/7ar-chat/harness/core/sandbox/sandboxtest"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/features/artifacts"
)

func TestPreviewServesImagesTextAndPDFsDirectly(t *testing.T) {
	// Images keep their own type, text and HTML are served as text/plain, a PDF as application/pdf, without any conversion.
	// Arrange
	r := newSBRig(t, artifacts.Options{})
	img, _ := r.svc.Upload(r.ctx, artifacts.UploadInput{ThreadID: r.th.ID, Login: "alice", Filename: "p.png", Data: pngBytes})
	txt := r.upload("n.txt", "hello")
	html := r.upload("page.html", "<b>x</b>")
	pdf, _ := r.svc.Upload(r.ctx, artifacts.UploadInput{ThreadID: r.th.ID, Login: "alice", Filename: "memo.pdf", Data: testdata(t, "memo.pdf")})

	// Act
	gotImg, errImg := r.svc.Preview(r.ctx, img, 0)
	gotTxt, errTxt := r.svc.Preview(r.ctx, txt, 1)
	gotHTML, errHTML := r.svc.Preview(r.ctx, html, 0)
	gotPDF, errPDF := r.svc.Preview(r.ctx, pdf, 0)

	// Assert
	for _, err := range []error{errImg, errTxt, errHTML, errPDF} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if gotImg.ContentType != "image/png" || gotTxt.ContentType != "text/plain; charset=utf-8" || string(gotTxt.Data) != "hello" ||
		gotHTML.ContentType != "text/plain; charset=utf-8" || gotPDF.ContentType != "application/pdf" {
		t.Fatalf("img %q txt %q html %q pdf %q", gotImg.ContentType, gotTxt.ContentType, gotHTML.ContentType, gotPDF.ContentType)
	}
}

func TestPreviewRefusesUnpreviewableAndMasqueradingFiles(t *testing.T) {
	// A zip or unknown type, a file recorded with a signature type its extension does not claim, and PDF/Office bytes behind an old text record are never served raw.
	// Arrange
	r := newSBRig(t, artifacts.Options{})
	zip := r.upload("a.zip", string(zipBytes(t, map[string]string{"a": "b"})))
	agentSB := r.sandbox()
	agentSB.Put("/workspace/memo.txt", string(testdata(t, "memo.pdf"))) // written by the agent: recorded as application/pdf by its signature
	r.snapshot(agentSB)
	renamed := r.art("/workspace/memo.txt")
	legacy := r.upload("old.txt", "plain")
	// A version stored before the signature-aware content type: a text record over PDF bytes.
	_, _, err := r.mem.PutArtifactVersion(r.ctx, store.PutArtifact{ThreadID: r.th.ID, UserLogin: "alice", Path: legacy.Path, Name: legacy.Name,
		MimeType: "text/plain", Kind: store.ArtifactUpload, SizeBytes: 4, SHA256: sum(testdata(t, "memo.pdf")), Force: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = r.mem.PutBlob(r.ctx, sum(testdata(t, "memo.pdf")), testdata(t, "memo.pdf"))
	legacyNow, _ := r.mem.GetArtifact(r.ctx, legacy.ID)

	// Act
	_, zipErr := r.svc.Preview(r.ctx, zip, 0)
	_, renamedErr := r.svc.Preview(r.ctx, renamed, 0)
	_, legacyErr := r.svc.Preview(r.ctx, legacyNow, 0)

	// Assert
	for name, err := range map[string]error{"zip": zipErr, "renamed pdf": renamedErr, "legacy record": legacyErr} {
		if !errors.Is(err, artifacts.ErrNotPreviewable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if renamed.MimeType != "application/pdf" {
		t.Errorf("renamed PDF recorded as %q", renamed.MimeType)
	}
}

func TestPreviewReportsMissingVersionsAndContent(t *testing.T) {
	// An unknown version or a lost blob is an error, not an empty preview.
	// Arrange
	r := newSBRig(t, artifacts.Options{})
	a := r.upload("n.txt", "hello")
	_ = r.mem.DeleteBlob(r.ctx, a.SHA256)

	// Act
	_, noVersion := r.svc.Preview(r.ctx, a, 7)
	_, noBlob := r.svc.Preview(r.ctx, a, 1)

	// Assert
	if !errors.Is(noVersion, store.ErrNotFound) || !errors.Is(noBlob, artifacts.ErrBlobNotFound) {
		t.Fatalf("version %v blob %v", noVersion, noBlob)
	}
}

// previewWriteFails stores content but refuses the cached preview.
type previewWriteFails struct{ *failBlobs }

func (p *previewWriteFails) Put(ctx context.Context, key string, data []byte) error {
	if strings.HasPrefix(key, "preview/") {
		return errors.New("bucket full")
	}
	return p.failBlobs.Put(ctx, key, data)
}

func TestDeliverTypesTheFileByName(t *testing.T) {
	// A delivered file carries the content type of its name.
	// Arrange
	r := newSBRig(t, artifacts.Options{})

	// Act
	d, err := r.svc.Deliver(r.ctx, "report.pdf", []byte("x"))

	// Assert
	if err != nil || d.ContentType != "application/pdf" || string(d.Data) != "x" {
		t.Fatalf("delivery %+v %v", d, err)
	}
}

func TestContentAndVersionResolveVersionsAndSurfaceFailures(t *testing.T) {
	// Version 0 is the latest; older versions stay readable; a failed lookup or lost blob is reported.
	// Arrange
	r := newSBRig(t, artifacts.Options{})
	sb := r.sandbox()
	sb.Put("/workspace/a.txt", "v1")
	r.snapshot(sb)
	sb.Put("/workspace/a.txt", "version two")
	r.snapshot(sb)
	a := r.art("/workspace/a.txt")

	// Act
	latest, vLatest, err0 := r.svc.Content(r.ctx, a, 0)
	first, _, err1 := r.svc.Content(r.ctx, a, 1)
	_, _, errMissing := r.svc.Content(r.ctx, a, 9)
	versions, errVersions := r.svc.ListArtifactVersions(r.ctx, a.ID)
	listed, errList := r.svc.ListArtifacts(r.ctx, r.th.ID)

	// Assert
	if err0 != nil || string(latest) != "version two" || vLatest.Version != 2 || err1 != nil || string(first) != "v1" {
		t.Fatalf("latest %q %v first %q %v", latest, err0, first, err1)
	}
	if !errors.Is(errMissing, store.ErrNotFound) || errVersions != nil || len(versions) != 2 || errList != nil || len(listed) != 1 {
		t.Fatalf("missing %v versions %d %v listed %d %v", errMissing, len(versions), errVersions, len(listed), errList)
	}
}

func TestRestoreVersionWritesTheOldContentAsANewVersion(t *testing.T) {
	// Restoring version 1 writes it into the sandbox and records it as a new latest version (history is kept).
	// Arrange
	r := newSBRig(t, artifacts.Options{})
	sb := r.sandbox()
	sb.Put("/workspace/a.txt", "first")
	r.snapshot(sb)
	sb.Put("/workspace/a.txt", "second")
	r.snapshot(sb)
	a := r.art("/workspace/a.txt")

	// Act
	got, err := r.svc.RestoreVersion(r.ctx, a, 1)

	// Assert
	if err != nil || got.Version != 3 || got.SHA256 != sum([]byte("first")) || got.SandboxID != sb.ID() {
		t.Fatalf("restored %+v %v", got, err)
	}
	if content, _ := sb.File("/workspace/a.txt"); content != "first" {
		t.Fatalf("sandbox content %q", content)
	}
	if changes := r.snapshot(sb); len(changes) != 0 {
		t.Fatalf("the restored file was seen as a new change: %v", changes)
	}
}

func TestRestoreVersionFailures(t *testing.T) {
	// Unknown versions, a disabled sandbox, a failed acquire, the lock, and a failed write are reported; a sandbox found gone is invalidated.
	boom := errors.New("boom")
	t.Run("unknown version", func(t *testing.T) {
		// Arrange
		r := newSBRig(t, artifacts.Options{})
		a := r.upload("a.txt", "x")

		// Act
		_, err := r.svc.RestoreVersion(r.ctx, a, 5)

		// Assert
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("sandbox disabled", func(t *testing.T) {
		// Arrange
		r := newSBRig(t, artifacts.Options{})
		a := r.upload("a.txt", "x")
		r.svc.Sandbox = &fakeMgr{disabled: true}
		noMgr := artifacts.New(r.mem, artifacts.PGBlobs{S: r.mem}, nil, artifacts.Options{})

		// Act
		_, err := r.svc.RestoreVersion(r.ctx, a, 0)
		_, errNil := noMgr.RestoreVersion(r.ctx, a, 0)

		// Assert
		if !errors.Is(err, artifacts.ErrSandboxDisabled) || !errors.Is(errNil, artifacts.ErrSandboxDisabled) {
			t.Fatalf("err %v %v", err, errNil)
		}
	})
	t.Run("acquire failure", func(t *testing.T) {
		// Arrange
		r := newSBRig(t, artifacts.Options{})
		a := r.upload("a.txt", "x")
		r.svc.Sandbox = &fakeMgr{acquire: func(int) (sandbox.Sandbox, error) { return nil, boom }}

		// Act
		_, err := r.svc.RestoreVersion(r.ctx, a, 0)

		// Assert
		if !errors.Is(err, boom) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("lock failure", func(t *testing.T) {
		// Arrange
		r := newSBRig(t, artifacts.Options{})
		a := r.upload("a.txt", "x")
		r.sandbox()
		r.withStore(&faultStore{Store: r.mem, lockErr: boom}, nil, artifacts.Options{})

		// Act
		_, err := r.svc.RestoreVersion(r.ctx, a, 0)

		// Assert
		if !errors.Is(err, boom) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("write failure", func(t *testing.T) {
		// Arrange
		r := newSBRig(t, artifacts.Options{})
		a := r.upload("a.txt", "x")
		sb := r.sandbox()
		sb.SetWriteErr(func(string) error { return boom })

		// Act
		_, err := r.svc.RestoreVersion(r.ctx, a, 0)

		// Assert
		if !errors.Is(err, boom) || r.art("/workspace/a.txt").Version != 1 {
			t.Fatalf("err %v artifact %+v", err, r.art("/workspace/a.txt"))
		}
	})
	t.Run("sandbox gone during the write", func(t *testing.T) {
		// Arrange
		r := newSBRig(t, artifacts.Options{})
		a := r.upload("a.txt", "x")
		dying := sandboxtest.NewSandbox("sbx-dying")
		dying.SetWriteErr(func(string) error { return errGone })
		mgr := &fakeMgr{acquire: func(int) (sandbox.Sandbox, error) { return dying, nil }}
		r.svc.Sandbox = mgr

		// Act
		_, err := r.svc.RestoreVersion(r.ctx, a, 0)

		// Assert
		if !sandbox.IsGone(err) || len(mgr.invalidated) != 1 || mgr.invalidated[0] != "sbx-dying" {
			t.Fatalf("err %v invalidated %v", err, mgr.invalidated)
		}
	})
}

func TestTreeListsDirectChildrenWithDirectoriesFirst(t *testing.T) {
	// Tree shows the direct files of a directory and its sub-directories (once, with the newest update time), skips deleted files, and sorts directories before files by name.
	// Arrange
	r := newSBRig(t, artifacts.Options{})
	sb := r.sandbox()
	for p, c := range map[string]string{
		"/workspace/outputs/b.txt": "b", "/workspace/outputs/a.txt": "a", "/workspace/outputs/charts/one.png": "1",
		"/workspace/outputs/charts/two.png": "2", "/workspace/outputs/data/x.csv": "x", "/workspace/outputs/gone.txt": "g",
		"/workspace/outputs2/other.txt": "o", "/workspace/top.txt": "t",
	} {
		sb.Put(p, c)
	}
	r.snapshot(sb)
	sb.Remove("/workspace/outputs/gone.txt")
	sb.Put("/workspace/outputs/charts/two.png", "22")
	r.snapshot(sb)

	// Act
	entries, err := r.svc.Tree(r.ctx, r.th.ID, "/workspace/outputs/")
	root, rootErr := r.svc.Tree(r.ctx, r.th.ID, "/workspace")
	_, failErr := artifacts.New(&faultStore{Store: r.mem, listErr: errors.New("db down")}, nil, nil, artifacts.Options{}).Tree(r.ctx, r.th.ID, "/workspace")

	// Assert
	var got []string
	for _, e := range entries {
		got = append(got, e.Type+":"+e.Name)
	}
	if err != nil || strings.Join(got, ",") != "directory:charts,directory:data,file:a.txt,file:b.txt" {
		t.Fatalf("entries %v err %v", got, err)
	}
	charts := entries[0]
	two := r.art("/workspace/outputs/charts/two.png")
	if charts.Path != "/workspace/outputs/charts" || !charts.ModifiedAt.Equal(two.UpdatedAt) {
		t.Fatalf("charts %+v want modified %v", charts, two.UpdatedAt)
	}
	if entries[2].Size != 1 || entries[2].Path != "/workspace/outputs/a.txt" {
		t.Fatalf("file entry %+v", entries[2])
	}
	if rootErr != nil || len(root) != 3 || root[0].Name != "outputs" || root[1].Name != "outputs2" || root[2].Name != "top.txt" {
		t.Fatalf("root %+v %v", root, rootErr)
	}
	if failErr == nil {
		t.Fatal("a listing failure must be returned")
	}
}
