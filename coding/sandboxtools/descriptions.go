package sandboxtools

import "context"

// Every request carries these texts, so they are kept short.

const execDesc = `Run a bash command (cwd /workspace). Returns JSON {stdout, stderr, exitCode, truncated?, outputPath?}; a non-zero exitCode is reported, not raised.
Long output is cut (head and tail kept); outputPath then holds it all. A command still running after timeoutSeconds (default 120, max 1800) continues as a background job (jobId): use job_output and job_kill.`

const readDesc = `Read a text file (path absolute or relative to /workspace) as numbered lines. offset is the 1-based first line, limit the number of lines (default 2000).`

const searchDesc = `Search file contents with a regular expression (ripgrep): matching lines with their line numbers. path is a directory or a file (default /workspace); glob filters file names (e.g. "*.go"); ignoreCase makes it case-insensitive. .git is not searched.
Returns JSON {matches: [{path, line, text}], truncated} with at most maxResults matches (default 100, max 500). Then read_file with offset to see the context of a match.`

const writeDesc = `Create or overwrite a file with the full content given (parent directories are created). Returns JSON {path, bytesWritten}.
For a large file, write it in parts (several files, or write then edit_file). To change an existing file use edit_file.`

const listDesc = `List files and directories. path defaults to /workspace, depth to 2 (at most 5). Returns JSON {path, entries: [{path, type, size}], truncated?} with at most 500 entries.`

const editDesc = `Replace text in an existing file. oldText must match exactly once (or set replaceAll); if there is no exact match, a unique match that ignores indentation and trailing spaces is used. Returns JSON {path, replacements, matched}.
Read the file with read_file first and copy oldText from it: an edit is refused when you have not read the file in this conversation or it changed since you last saw it (re-read it). On a miss the error shows the closest lines.`

// readFileInput is read_file's input.
type readFileInput struct {
	Path   string `json:"path" jsonschema_description:"File path, absolute or relative to /workspace"`
	Offset int    `json:"offset,omitempty" jsonschema_description:"1-based line to start from (default 1)"`
	Limit  int    `json:"limit,omitempty" jsonschema_description:"Maximum number of lines (default 2000)"`
}

func (b *binding) readFile(ctx context.Context, in readFileInput) (string, error) {
	return b.read(ctx, readInput{Path: in.Path, Offset: in.Offset, Limit: in.Limit})
}
