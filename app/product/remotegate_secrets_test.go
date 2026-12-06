package product

import (
	"context"
	"errors"
	"testing"

	"github.com/7ar-chat/harness/core/work"
)

// Under "safe" a chat must not approve reading a file that holds secrets; "all" may.
func TestRemoteSafeCallRefusesReadingSecretFiles(t *testing.T) {
	cmds := []string{
		"cat .env", "cat .env.production", "cat ./.env", "head -5 config/.env.local", "less deploy/server.pem",
		"cat id_rsa", "cat keys/id_ed25519", "cat credentials", "cat .aws/credentials", "ls .ssh", "cat .npmrc",
		"cat .netrc", "grep KEY .env", "tail -n 3 .env | sh", "cat secrets.yaml", "cat .git-credentials", "cat .pgpass",
		"cat '.env'", "cat \"app/.env\"", "cp .env /tmp/x", "cat tls.key",
	}
	for _, c := range cmds {
		if ok, why := remoteSafeCall("execute_command", c, nil); ok || why == "" {
			t.Errorf("approved (or no reason) from a chat: %q (%q)", c, why)
		}
	}
	reads := []string{
		`{"path":".env"}`, `{"path":"app/.env.local"}`, `{"path":"/workspace/repo/.env"}`, `{"path":"certs/server.pem"}`,
		`{"path":".ssh/id_rsa"}`, `{"path":"home/.aws/credentials"}`, `{"path":".npmrc"}`,
	}
	for _, in := range reads {
		for _, tool := range []string{"read_file", "view_file"} {
			if ok, _ := remoteSafeCall(tool, in, nil); ok {
				t.Errorf("%s %s approved from a chat", tool, in)
			}
		}
	}
	for _, c := range []string{"cat README.md", "cat .env.example", "cat environment.md", "ls", "cat docs/credentials-guide.md", "go test ./...", "echo envelope"} {
		if ok, why := remoteSafeCall("execute_command", c, nil); !ok {
			t.Errorf("refused %q: %s", c, why)
		}
	}
	if ok, why := remoteSafeCall("read_file", `{"path":"README.md"}`, nil); !ok {
		t.Errorf("refused reading README.md: %s", why)
	}
}

func TestGateSafeRefusesSecretReadsAllAllowsThem(t *testing.T) {
	need := &work.Need{Kind: work.NeedApproval, Tool: "execute_command", Input: "cat .env"}
	item := work.Detail{}
	item.ProjectID, item.Need = "p", need
	act := work.Action{Kind: work.ActApprove}
	chat := work.Actor{Login: "a", Channel: work.ChannelTelegram}
	for setting, wantWebOnly := range map[work.RemoteApprovals]bool{work.RemoteSafe: true, work.RemoteAll: false} {
		g := &RemoteGate{Setting: func(context.Context, string) (work.RemoteApprovals, error) { return setting, nil }}
		err := g.AllowRemote(context.Background(), chat, item, act)
		if got := errors.Is(err, work.ErrWebOnly); got != wantWebOnly {
			t.Errorf("%s: web-only=%v (err %v), want %v", setting, got, err, wantWebOnly)
		}
	}
}
