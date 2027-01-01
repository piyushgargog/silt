package siltpm

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var closingIssueRe = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s+#(\d+)\b`)

// extractClosingIssues extracts GitHub issue numbers referenced by closing keywords.
func extractClosingIssues(msg string) []int {
	matches := closingIssueRe.FindAllStringSubmatch(msg, -1)
	seen := map[int]bool{}
	var out []int
	for _, m := range matches {
		if n, err := strconv.Atoi(m[1]); err == nil && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// verifyGitHubSignature strictly verifies X-Hub-Signature-256 HMAC-SHA256.
func verifyGitHubSignature(body []byte, secret, sigHeader string) bool {
	if secret == "" || !strings.HasPrefix(sigHeader, "sha256=") {
		return false
	}
	want, err := hex.DecodeString(strings.TrimPrefix(sigHeader, "sha256="))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), want)
}

// applyGitHubWebhookEvent updates matching gh:#N Silt tasks for issues, pull_request, and workflow_run events.
func applyGitHubWebhookEvent(p *Project, event string, payload []byte) (string, bool, error) {
	var data map[string]any
	if err := json.Unmarshal(payload, &data); err != nil {
		return "", false, fail(2, "invalid webhook JSON: %v", err)
	}
	action, _ := data["action"].(string)
	switch event {
	case "issues":
		iss, _ := data["issue"].(map[string]any)
		num, _ := iss["number"].(float64)
		title, _ := iss["title"].(string)
		marker := fmt.Sprintf("gh:#%d", int(num))
		if int(num) <= 0 {
			return "ignored issues event without number", false, nil
		}
		var found *Task
		for _, t := range p.Tasks {
			if t.Deleted == nil {
				for _, tag := range t.Tags {
					if tag == marker {
						found = t
						break
					}
				}
			}
		}
		if found == nil && (action == "opened" || action == "reopened") {
			t := p.add(title)
			t.Tags = append(t.Tags, marker)
			return "created task " + t.ID + " for " + marker, true, nil
		}
		if found != nil {
			if action == "closed" && found.State != "done" {
				now := time.Now().UTC()
				found.State = "done"
				found.Completed = &now
				return "closed task " + found.ID + " for " + marker, true, nil
			}
			if action == "reopened" && found.State == "done" {
				found.State = "ready"
				found.Completed = nil
				return "reopened task " + found.ID + " for " + marker, true, nil
			}
		}
		return "no change for " + marker, false, nil

	case "pull_request":
		pr, _ := data["pull_request"].(map[string]any)
		merged, _ := pr["merged"].(bool)
		body, _ := pr["body"].(string)
		title, _ := pr["title"].(string)
		if action == "closed" && merged {
			nums := extractClosingIssues(title + "\n" + body)
			changed := 0
			for _, n := range nums {
				marker := fmt.Sprintf("gh:#%d", n)
				for _, t := range p.Tasks {
					if t.Deleted == nil && t.State != "done" {
						for _, tag := range t.Tags {
							if tag == marker {
								now := time.Now().UTC()
								t.State = "done"
								t.Completed = &now
								changed++
							}
						}
					}
				}
			}
			fireAutomations(p, "pr.merged", title)
			return fmt.Sprintf("pr.merged closed %d linked task(s)", changed), changed > 0, nil
		}
		return "ignored pull_request action " + action, false, nil

	case "workflow_run":
		wr, _ := data["workflow_run"].(map[string]any)
		concl, _ := wr["conclusion"].(string)
		name, _ := wr["name"].(string)
		if action == "completed" && (concl == "failure" || concl == "timed_out" || concl == "cancelled") {
			cnt := fireAutomations(p, "ci.failed", name)
			return fmt.Sprintf("ci.failed (%s) triggered %d automation(s)", name, cnt), cnt > 0, nil
		}
		return "ignored workflow_run conclusion " + concl, false, nil
	}
	return "ignored event " + event, false, nil
}

func runGHWithStdin(dir string, timeout time.Duration, stdin string, args ...string) ([]byte, error) {
	if _, err := exec.LookPath("gh"); err != nil {
		return nil, fail(6, "gh CLI not found on PATH (install GitHub CLI and run `gh auth login`)")
	}
	cmd := exec.Command("gh", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdin = strings.NewReader(stdin)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	timer := time.AfterFunc(timeout, func() { _ = cmd.Process.Kill() })
	defer timer.Stop()
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fail(6, "gh %s failed: %.400s", strings.Join(args[:min(2, len(args))], " "), msg)
	}
	return out.Bytes(), nil
}

func (a *App) githubOpsCommands(root, gh, prGrp, issueGrp *cobra.Command) {
	// ── PR review / merge / checkout / diff ──────────────────────────────────
	prReview := a.projectCommand(prGrp, "review [NUMBER]", "Submit a PR review (approve, request-changes, or comment; requires --yes)", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		yes, _ := c.Flags().GetBool("yes")
		if !yes {
			return fail(5, "pass --yes to submit a GitHub PR review")
		}
		approve, _ := c.Flags().GetBool("approve")
		reqChg, _ := c.Flags().GetBool("request-changes")
		body, _ := c.Flags().GetString("body")
		ghArgs := []string{"pr", "review"}
		if len(args) == 1 {
			ghArgs = append(ghArgs, args[0])
		}
		switch {
		case approve:
			ghArgs = append(ghArgs, "--approve")
		case reqChg:
			ghArgs = append(ghArgs, "--request-changes")
		default:
			ghArgs = append(ghArgs, "--comment")
		}
		if body != "" {
			ghArgs = append(ghArgs, "--body", body)
		}
		if _, err := runGH(c.Context(), p.Root, 20*time.Second, ghArgs...); err != nil {
			return err
		}
		return a.out(map[string]any{"reviewed": true}, "Submitted PR review")
	})
	prReview.Flags().Bool("approve", false, "Approve the pull request")
	prReview.Flags().Bool("request-changes", false, "Request changes on the pull request")
	prReview.Flags().String("body", "", "Review comment body")
	prReview.Flags().Bool("yes", false, "Confirm submitting review on GitHub")

	prMerge := a.projectCommand(prGrp, "merge [NUMBER]", "Merge a GitHub pull request (requires --yes)", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		yes, _ := c.Flags().GetBool("yes")
		if !yes {
			return fail(5, "pass --yes to merge a GitHub pull request")
		}
		squash, _ := c.Flags().GetBool("squash")
		rebase, _ := c.Flags().GetBool("rebase")
		delBr, _ := c.Flags().GetBool("delete-branch")
		ghArgs := []string{"pr", "merge"}
		if len(args) == 1 {
			ghArgs = append(ghArgs, args[0])
		}
		switch {
		case squash:
			ghArgs = append(ghArgs, "--squash")
		case rebase:
			ghArgs = append(ghArgs, "--rebase")
		default:
			ghArgs = append(ghArgs, "--merge")
		}
		if delBr {
			ghArgs = append(ghArgs, "--delete-branch")
		}
		if _, err := runGH(c.Context(), p.Root, 30*time.Second, ghArgs...); err != nil {
			return err
		}
		return a.out(map[string]any{"merged": true}, "Merged pull request")
	})
	prMerge.Flags().Bool("squash", false, "Squash merge")
	prMerge.Flags().Bool("rebase", false, "Rebase merge")
	prMerge.Flags().Bool("delete-branch", false, "Delete head branch after merge")
	prMerge.Flags().Bool("yes", false, "Confirm merging on GitHub")

	a.projectCommand(prGrp, "checkout NUMBER", "Checkout a GitHub PR locally via gh", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		out, err := runGH(c.Context(), p.Root, 30*time.Second, "pr", "checkout", args[0])
		if err != nil {
			return err
		}
		return a.out(map[string]any{"pr": args[0], "output": strings.TrimSpace(string(out))}, "Checked out PR #%s", args[0])
	})

	a.projectCommand(prGrp, "diff [NUMBER]", "View unified diff for a GitHub PR", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		ghArgs := []string{"pr", "diff"}
		if len(args) == 1 {
			ghArgs = append(ghArgs, args[0])
		}
		out, err := runGH(c.Context(), p.Root, 30*time.Second, ghArgs...)
		if err != nil {
			return err
		}
		return a.out(map[string]any{"diff": string(out)}, "%s", string(out))
	})

	// ── Issue close / reopen / edit ──────────────────────────────────────────
	issueClose := a.projectCommand(issueGrp, "close NUMBER", "Close a GitHub issue (requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to close issue #%s", args[0])
		}
		ghArgs := []string{"issue", "close", args[0]}
		if cm, _ := c.Flags().GetString("comment"); cm != "" {
			ghArgs = append(ghArgs, "--comment", cm)
		}
		if _, err := runGH(c.Context(), p.Root, 20*time.Second, ghArgs...); err != nil {
			return err
		}
		return a.out(map[string]any{"number": args[0], "state": "closed"}, "Closed issue #%s", args[0])
	})
	issueClose.Flags().String("comment", "", "Optional closing comment")
	issueClose.Flags().Bool("yes", false, "Confirm closing the issue")

	issueReopen := a.projectCommand(issueGrp, "reopen NUMBER", "Reopen a closed GitHub issue (requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to reopen issue #%s", args[0])
		}
		if _, err := runGH(c.Context(), p.Root, 20*time.Second, "issue", "reopen", args[0]); err != nil {
			return err
		}
		return a.out(map[string]any{"number": args[0], "state": "open"}, "Reopened issue #%s", args[0])
	})
	issueReopen.Flags().Bool("yes", false, "Confirm reopening the issue")

	issueEdit := a.projectCommand(issueGrp, "edit NUMBER", "Edit a GitHub issue title, body, or labels (requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to edit issue #%s", args[0])
		}
		ghArgs := []string{"issue", "edit", args[0]}
		if v, _ := c.Flags().GetString("title"); v != "" {
			ghArgs = append(ghArgs, "--title", v)
		}
		if v, _ := c.Flags().GetString("body"); v != "" {
			ghArgs = append(ghArgs, "--body", v)
		}
		if v, _ := c.Flags().GetString("add-label"); v != "" {
			ghArgs = append(ghArgs, "--add-label", v)
		}
		if v, _ := c.Flags().GetString("remove-label"); v != "" {
			ghArgs = append(ghArgs, "--remove-label", v)
		}
		if _, err := runGH(c.Context(), p.Root, 20*time.Second, ghArgs...); err != nil {
			return err
		}
		return a.out(map[string]any{"number": args[0], "edited": true}, "Updated issue #%s", args[0])
	})
	issueEdit.Flags().String("title", "", "New issue title")
	issueEdit.Flags().String("body", "", "New issue body")
	issueEdit.Flags().String("add-label", "", "Add label")
	issueEdit.Flags().String("remove-label", "", "Remove label")
	issueEdit.Flags().Bool("yes", false, "Confirm editing the issue")

	// ── Runs watch / rerun / log-failed & workflow run ───────────────────────
	runGrp := &cobra.Command{Use: "run", Short: "Watch, rerun, or fetch failing logs for GitHub Actions runs"}
	gh.AddCommand(runGrp)
	a.projectCommand(runGrp, "watch [ID]", "Watch a GitHub Actions workflow run until completion", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		ghArgs := []string{"run", "watch", "--exit-status"}
		if len(args) == 1 {
			ghArgs = append(ghArgs, args[0])
		}
		out, err := runGH(c.Context(), p.Root, 10*time.Minute, ghArgs...)
		if err != nil {
			return err
		}
		return a.out(map[string]any{"output": string(out)}, "%s", string(out))
	})
	rerunCmd := a.projectCommand(runGrp, "rerun ID", "Rerun a GitHub Actions workflow run (requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to rerun workflow %s", args[0])
		}
		if _, err := runGH(c.Context(), p.Root, 30*time.Second, "run", "rerun", args[0]); err != nil {
			return err
		}
		return a.out(map[string]any{"run_id": args[0], "rerun": true}, "Triggered rerun for %s", args[0])
	})
	rerunCmd.Flags().Bool("yes", false, "Confirm rerunning the workflow")
	a.projectCommand(runGrp, "log-failed [ID]", "Print failing step logs from a GitHub Actions run (agent-ready)", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		ghArgs := []string{"run", "view", "--log-failed"}
		if len(args) == 1 {
			ghArgs = append(ghArgs, args[0])
		}
		out, err := runGH(c.Context(), p.Root, 30*time.Second, ghArgs...)
		if err != nil {
			return err
		}
		return a.out(map[string]any{"logs": string(out)}, "%s", string(out))
	})

	wfGrp := &cobra.Command{Use: "workflow", Short: "Dispatch GitHub Actions workflows"}
	gh.AddCommand(wfGrp)
	wfRun := a.projectCommand(wfGrp, "run WORKFLOW", "Trigger a workflow_dispatch run (requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to trigger workflow %s", args[0])
		}
		ref, _ := c.Flags().GetString("ref")
		fields, _ := c.Flags().GetStringSlice("field")
		ghArgs := []string{"workflow", "run", args[0]}
		if ref != "" {
			ghArgs = append(ghArgs, "--ref", ref)
		}
		for _, f := range fields {
			ghArgs = append(ghArgs, "-f", f)
		}
		if _, err := runGH(c.Context(), p.Root, 30*time.Second, ghArgs...); err != nil {
			return err
		}
		return a.out(map[string]any{"workflow": args[0], "dispatched": true}, "Dispatched workflow %s", args[0])
	})
	wfRun.Flags().String("ref", "", "Git branch or tag ref")
	wfRun.Flags().StringSlice("field", nil, "Input field key=value")
	wfRun.Flags().Bool("yes", false, "Confirm dispatching workflow")

	// ── Gists, Repo, Codespaces, Secrets & Variables ─────────────────────────
	gistGrp := &cobra.Command{Use: "gist", Short: "List, view, or create GitHub gists"}
	gh.AddCommand(gistGrp)
	a.projectCommand(gistGrp, "list", "List gists", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		out, err := runGH(c.Context(), p.Root, 20*time.Second, "gist", "list")
		if err != nil {
			return err
		}
		return a.out(map[string]any{"output": string(out)}, "%s", string(out))
	})
	a.projectCommand(gistGrp, "view ID", "View a gist", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		out, err := runGH(c.Context(), p.Root, 20*time.Second, "gist", "view", args[0])
		if err != nil {
			return err
		}
		return a.out(map[string]any{"output": string(out)}, "%s", string(out))
	})
	gCreate := a.projectCommand(gistGrp, "create FILE", "Create a gist from a file (requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to create a GitHub gist")
		}
		pub, _ := c.Flags().GetBool("public")
		desc, _ := c.Flags().GetString("desc")
		ghArgs := []string{"gist", "create", args[0]}
		if pub {
			ghArgs = append(ghArgs, "--public")
		}
		if desc != "" {
			ghArgs = append(ghArgs, "--desc", desc)
		}
		out, err := runGH(c.Context(), p.Root, 30*time.Second, ghArgs...)
		if err != nil {
			return err
		}
		return a.out(map[string]any{"url": strings.TrimSpace(string(out))}, "%s", strings.TrimSpace(string(out)))
	})
	gCreate.Flags().Bool("public", false, "Make gist public (default secret)")
	gCreate.Flags().String("desc", "", "Gist description")
	gCreate.Flags().Bool("yes", false, "Confirm creating gist")

	repoGrp := &cobra.Command{Use: "repo", Short: "Create, fork, or inspect GitHub repositories"}
	gh.AddCommand(repoGrp)
	a.projectCommand(repoGrp, "view", "View linked GitHub repository details", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		out, err := runGH(c.Context(), p.Root, 20*time.Second, "repo", "view", "--json", "nameWithOwner,description,visibility,defaultBranchRef,url,stargazerCount,forkCount")
		if err != nil {
			return err
		}
		var data map[string]any
		_ = json.Unmarshal(out, &data)
		return a.out(data, "%v (%v) · %v", data["nameWithOwner"], data["visibility"], data["url"])
	})
	rCreate := a.projectCommand(repoGrp, "create NAME", "Create a GitHub repository (requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to create GitHub repo %s", args[0])
		}
		pub, _ := c.Flags().GetBool("public")
		vis := "--private"
		if pub {
			vis = "--public"
		}
		out, err := runGH(c.Context(), p.Root, 30*time.Second, "repo", "create", args[0], vis)
		if err != nil {
			return err
		}
		return a.out(map[string]any{"output": strings.TrimSpace(string(out))}, "%s", strings.TrimSpace(string(out)))
	})
	rCreate.Flags().Bool("public", false, "Create public repository (default private)")
	rCreate.Flags().Bool("yes", false, "Confirm creating repo")
	rFork := a.projectCommand(repoGrp, "fork REPO", "Fork a GitHub repository (requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to fork %s", args[0])
		}
		out, err := runGH(c.Context(), p.Root, 30*time.Second, "repo", "fork", args[0], "--clone=false")
		if err != nil {
			return err
		}
		return a.out(map[string]any{"output": strings.TrimSpace(string(out))}, "%s", strings.TrimSpace(string(out)))
	})
	rFork.Flags().Bool("yes", false, "Confirm forking repo")

	csGrp := &cobra.Command{Use: "codespace", Short: "List or inspect GitHub Codespaces"}
	gh.AddCommand(csGrp)
	a.projectCommand(csGrp, "list", "List Codespaces", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		out, err := runGH(c.Context(), p.Root, 20*time.Second, "codespace", "list", "--json", "name,repository,state,displayName")
		if err != nil {
			return err
		}
		var data []map[string]any
		_ = json.Unmarshal(out, &data)
		return a.out(data, "%d codespace(s)", len(data))
	})

	// Secrets & variables (values come from env var, never argv!)
	for _, kind := range []string{"secret", "variable"} {
		k := kind
		grp := &cobra.Command{Use: k, Short: fmt.Sprintf("Manage GitHub Actions %ss (values read from env, never argv)", k)}
		gh.AddCommand(grp)
		a.projectCommand(grp, "list", fmt.Sprintf("List %ss", k), cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
			out, err := runGH(c.Context(), p.Root, 20*time.Second, k, "list")
			if err != nil {
				return err
			}
			return a.out(map[string]any{"output": string(out)}, "%s", string(out))
		})
		setCmd := a.projectCommand(grp, "set NAME", fmt.Sprintf("Set %s from --value-env ENV (requires --yes)", k), cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
			if yes, _ := c.Flags().GetBool("yes"); !yes {
				return fail(5, "pass --yes to set GitHub %s %s", k, args[0])
			}
			envName, _ := c.Flags().GetString("value-env")
			if envName == "" {
				return fail(2, "--value-env ENV is required (keeps secrets out of argv)")
			}
			val, ok := os.LookupEnv(envName)
			if !ok {
				return fail(2, "environment variable %s is not set", envName)
			}
			if _, err := runGHWithStdin(p.Root, 20*time.Second, val, k, "set", args[0]); err != nil {
				return err
			}
			return a.out(map[string]any{"name": args[0], "kind": k, "set": true}, "Set %s %s", k, args[0])
		})
		setCmd.Flags().String("value-env", "", "Environment variable containing the value")
		setCmd.Flags().Bool("yes", false, "Confirm mutation on GitHub")
		delCmd := a.projectCommand(grp, "delete NAME", fmt.Sprintf("Delete %s (requires --yes)", k), cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
			if yes, _ := c.Flags().GetBool("yes"); !yes {
				return fail(5, "pass --yes to delete GitHub %s %s", k, args[0])
			}
			if _, err := runGH(c.Context(), p.Root, 20*time.Second, k, "delete", args[0]); err != nil {
				return err
			}
			return a.out(map[string]any{"name": args[0], "kind": k, "deleted": true}, "Deleted %s %s", k, args[0])
		})
		delCmd.Flags().Bool("yes", false, "Confirm deletion on GitHub")
	}

	// ── GitHub Webhook receiver & event ingest ───────────────────────────────
	whGrp := &cobra.Command{Use: "webhook", Short: "Receive and process signed GitHub webhooks to sync Silt tasks"}
	root.AddCommand(whGrp)

	whIngest := a.projectCommand(whGrp, "ingest EVENT FILE", "Process a GitHub webhook JSON payload file locally", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		body, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		summary, changed, err := applyGitHubWebhookEvent(p, args[0], body)
		if err != nil {
			return err
		}
		if changed {
			if err := a.save(p, "Webhook "+args[0]+": "+summary, nil); err != nil {
				return err
			}
		}
		return a.out(map[string]any{"event": args[0], "changed": changed, "summary": summary}, "%s", summary)
	})
	_ = whIngest

	whListen := a.projectCommand(whGrp, "listen", "Run an HMAC-SHA256 verified GitHub webhook HTTP listener", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		addr, _ := c.Flags().GetString("addr")
		secretEnv, _ := c.Flags().GetString("secret-env")
		secret := os.Getenv(secretEnv)
		if secret == "" {
			return fail(2, "--secret-env %s must be set and non-empty", secretEnv)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/webhook/github", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
			if err != nil {
				http.Error(w, "bad body", http.StatusBadRequest)
				return
			}
			if !verifyGitHubSignature(body, secret, r.Header.Get("X-Hub-Signature-256")) {
				http.Error(w, "invalid signature", http.StatusUnauthorized)
				return
			}
			event := r.Header.Get("X-GitHub-Event")
			proj, err := a.resolve()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			summary, changed, err := applyGitHubWebhookEvent(proj, event, body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if changed {
				_ = a.save(proj, "Webhook "+event+": "+summary, nil)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "summary": summary, "changed": changed})
		})
		fmt.Fprintf(os.Stderr, "siltpm webhook listening on http://%s/webhook/github\n", addr)
		return http.ListenAndServe(addr, mux)
	})
	whListen.Flags().String("addr", "127.0.0.1:9095", "Listen address")
	whListen.Flags().String("secret-env", "SILTPM_WEBHOOK_SECRET", "Environment variable holding HMAC-SHA256 webhook secret")
}
