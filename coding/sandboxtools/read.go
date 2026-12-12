package sandboxtools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/7ar-chat/harness/core/sandbox"
	"github.com/7ar-chat/harness/engine/tools"
)

const maxImageBytes = 5 << 20

var imageMIME = map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp", ".gif": "image/gif"}

type readInput struct {
	Path   string `json:"path" jsonschema_description:"File path, absolute or relative to /workspace"`
	Offset int    `json:"offset,omitempty" jsonschema_description:"1-based line to start from (default 1); use the offset given at the end of the previous page"`
	Limit  int    `json:"limit,omitempty" jsonschema_description:"Maximum number of lines to return (default 2000; a page also stops at about 18,000 characters)"`
}

func (b *binding) read(ctx context.Context, in readInput) (string, error) {
	p, err := resolve(in.Path)
	if err != nil {
		return "", err
	}
	ext := strings.ToLower(path.Ext(p))
	if mime, ok := imageMIME[ext]; ok {
		return b.readImage(ctx, p, mime)
	}
	var data []byte
	var size int64
	if err := b.withSandbox(ctx, func(sb sandbox.Sandbox) error {
		var err error
		data, size, err = sb.ReadFile(ctx, p, maxReadBytes)
		return err
	}); err != nil {
		return "", mapFileErr(err, p)
	}
	head := data
	if len(head) > 8192 {
		head = head[:8192]
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return "", tools.Errorf("%s looks like a binary file (%d bytes) that read_file cannot show; inspect it with execute_command (e.g. file, xxd | head), or convert it first", p, size)
	}
	byteTruncated := size > int64(len(data))
	if !byteTruncated {
		b.p.seen.record(b.rc.ThreadID, p, data)
	}
	text := string(data)
	if text == "" {
		return fmt.Sprintf("[%s is empty]", p), nil
	}
	out, err := page(p, text, in.Offset, in.Limit)
	if err != nil {
		return "", err
	}
	if byteTruncated {
		out += fmt.Sprintf("[The file is %d bytes; only the first %d bytes were read. Use execute_command (e.g. tail -c, sed -n) or search_files for the rest.]\n", size, maxReadBytes)
	}
	if note := b.pathNote(ctx, p); note != "" {
		out += note + "\n"
	}
	return out, nil
}

// page renders lines offset.. of text as numbered lines, at most limit lines
// and about maxReadChars characters, with an exact continuation footer.
func page(p, text string, offset, limit int) (string, error) {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if offset < 1 {
		offset = 1
	}
	if limit <= 0 {
		limit = defaultReadLimit
	}
	if offset > len(lines) {
		return "", tools.Errorf("offset %d is past the end of %s (%d lines)", offset, p, len(lines))
	}
	var sbuf strings.Builder
	end := offset - 1
	for i := offset - 1; i < len(lines) && i < offset-1+limit; i++ {
		line := lines[i]
		if len(line) > maxLineChars {
			line = truncateUTF8(line, maxLineChars) + " [line truncated]"
		}
		row := fmt.Sprintf("%6d\t%s\n", i+1, line)
		if i > offset-1 && sbuf.Len()+len(row) > maxReadChars {
			break
		}
		sbuf.WriteString(row)
		end = i + 1
	}
	if end < len(lines) {
		fmt.Fprintf(&sbuf, "[Showing lines %d-%d of %d. Use offset=%d to read more.]\n", offset, end, len(lines), end+1)
	}
	return sbuf.String(), nil
}

type imageResult struct {
	Path  string `json:"path"`
	Image bool   `json:"image"`
	Bytes int    `json:"bytes"`
	Note  string `json:"note,omitempty"`
}

func (b *binding) readImage(ctx context.Context, p, mime string) (string, error) {
	var data []byte
	var size int64
	if err := b.withSandbox(ctx, func(sb sandbox.Sandbox) error {
		var err error
		data, size, err = sb.ReadFile(ctx, p, maxImageBytes+1)
		return err
	}); err != nil {
		return "", mapFileErr(err, p)
	}
	if size > maxImageBytes {
		return "", tools.Errorf("%s is %d bytes; images over 5 MiB cannot be shown (downscale it first, e.g. with Pillow)", p, size)
	}
	res := imageResult{Path: p, Image: true, Bytes: len(data)}
	if !tools.AttachImage(ctx, tools.Image{Path: p, MIMEType: mime, Data: data}) {
		res.Note = "this model cannot view images; describe the file from its metadata or the script that produced it"
	}
	out, _ := json.Marshal(res)
	return string(out), nil
}
