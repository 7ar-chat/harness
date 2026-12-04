package requirements

import "testing"

func TestOriginKeyOfTrackerIssues(t *testing.T) {
	for _, c := range []struct {
		o    Origin
		want string
	}{
		{Origin{Kind: SourceLinearIssue, Repo: "Acme", ID: "eng-7"}, "linear:acme:ENG-7"},
		{Origin{Kind: SourceJiraIssue, Repo: "acme.atlassian.net", ID: "PROJ-3"}, "jira:acme.atlassian.net:PROJ-3"},
		{Origin{Kind: SourceJiraIssue, Repo: "acme.atlassian.net"}, ""},
		{Origin{Kind: SourceLinearIssue, ID: "ENG-7"}, ""},
		{Origin{Kind: SourceTAPDStory, Repo: "1", ID: "2"}, "tapd:1:2"},
		{Origin{Kind: SourceGitHubIssue, Repo: "Acme/API", Number: 3}, "github:issue:acme/api#3"},
	} {
		if got := c.o.Key(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.o, got, c.want)
		}
	}
}
