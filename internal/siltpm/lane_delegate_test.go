package siltpm

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

type fakeLaneAdapter struct{ reply string }

func (f fakeLaneAdapter) Propose(context.Context, string, []byte) (string, error) {
	return f.reply, nil
}

func TestParseLaneProposal(t *testing.T) {
	prop, err := parseLaneProposal("```json\n{\"changes\":[{\"path\":\"a.go\",\"content\":\"package a\"},{\"path\":\"old.txt\",\"delete\":true}]}\n```")
	if err != nil || len(prop.Changes) != 2 || prop.Changes[1].Delete != true {
		t.Fatalf("unexpected proposal: %+v err=%v", prop, err)
	}
	for _, bad := range []string{
		`not json`,
		`{"changes":[]}`,
		`{"changes":[{"path":"../escape.go","content":"x"}]}`,
		`{"changes":[{"path":".env","content":"SECRET=1"}]}`,
		`{"changes":[{"path":"a.go","content":"1"},{"path":"a.go","content":"2"}]}`,
	} {
		if _, err := parseLaneProposal(bad); err == nil {
			t.Fatalf("expected error for %s", bad)
		}
	}
}

func TestMultiFileLaneDelegateApprove(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "LaneDemo")
	_ = os.WriteFile("alpha.txt", []byte("old alpha\n"), 0644)
	_ = os.WriteFile("beta.txt", []byte("old beta\n"), 0644)
	invoke(t, 0, "add", "Update alpha and beta")

	a := opened(t)
	p, err := a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	cmd.Flags().String("agent", "claude", "")
	cmd.Flags().Duration("timeout", 60*1e9, "")
	cmd.Flags().Bool("with-context", false, "")
	cmd.Flags().String("file", "", "")
	cmd.Flags().StringSlice("files", []string{"alpha.txt", "beta.txt"}, "")
	cmd.SetContext(context.Background())

	fake := fakeLaneAdapter{reply: `{"changes":[{"path":"alpha.txt","content":"new alpha\n"},{"path":"beta.txt","content":"new beta\n"},{"path":"gamma.txt","content":"added gamma\n"}]}`}
	if err := a.delegateLane(p, p.task("T1"), cmd, fake); err != nil {
		t.Fatal(err)
	}

	// Main working tree MUST remain untouched before approval!
	alpha, _ := os.ReadFile("alpha.txt")
	if string(alpha) != "old alpha\n" {
		t.Fatalf("main working tree mutated before approve: %q", string(alpha))
	}
	if _, err := os.Stat("gamma.txt"); !os.IsNotExist(err) {
		t.Fatal("gamma.txt must not exist before approve")
	}

	// Review shows unified diff across all 3 files.
	rev := invokeText(t, 0, "review", "T1")
	for _, want := range []string{"diff --git a/alpha.txt", "diff --git a/beta.txt", "diff --git a/gamma.txt", "+new alpha", "+added gamma"} {
		if !strings.Contains(rev, want) {
			t.Fatalf("review missing %q:\n%s", want, rev)
		}
	}

	// Verify + Approve merges agent/T1 into main atomically.
	invoke(t, 0, "verify", "T1")
	invoke(t, 0, "approve", "T1")

	alpha, _ = os.ReadFile("alpha.txt")
	beta, _ := os.ReadFile("beta.txt")
	gamma, err := os.ReadFile("gamma.txt")
	if string(alpha) != "new alpha\n" || string(beta) != "new beta\n" || err != nil || string(gamma) != "added gamma\n" {
		t.Fatalf("lane merge did not apply files: alpha=%q beta=%q gamma=%q err=%v", alpha, beta, gamma, err)
	}
	pct(t, 100)
}
