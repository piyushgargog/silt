package siltpm

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type ghIssue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	State  string `json:"state"`
	URL    string `json:"url"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func runGH(ctx context.Context, dir string, timeout time.Duration, args ...string) ([]byte, error) {
	if _, err := exec.LookPath("gh"); err != nil {
		return nil, fail(6, "gh CLI not found on PATH (install GitHub CLI and run `gh auth login`)")
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, "gh", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.Output()
	if err != nil {
		msg := err.Error()
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			msg = strings.TrimSpace(string(ee.Stderr))
		}
		return nil, fail(6, "gh %s failed: %.400s", strings.Join(args[:min(2, len(args))], " "), msg)
	}
	return out, nil
}

// importGHIssuesIntoProject adds GitHub issues as Silt tasks idempotently using gh:#N tags.
func importGHIssuesIntoProject(p *Project, issues []ghIssue) (added, skipped int) {
	existing := map[string]bool{}
	for _, t := range p.Tasks {
		for _, tag := range t.Tags {
			if strings.HasPrefix(tag, "gh:#") {
				existing[tag] = true
			}
		}
	}
	for _, iss := range issues {
		marker := fmt.Sprintf("gh:#%d", iss.Number)
		if existing[marker] {
			skipped++
			continue
		}
		t := p.add(iss.Title)
		t.Tags = append(t.Tags, marker)
		for _, lbl := range iss.Labels {
			clean := strings.TrimSpace(lbl.Name)
			if clean != "" && !slices.Contains(t.Tags, clean) {
				t.Tags = append(t.Tags, clean)
			}
		}
		if strings.EqualFold(iss.State, "closed") {
			now := time.Now().UTC()
			t.State = "done"
			t.Completed = &now
		}
		existing[marker] = true
		added++
	}
	return added, skipped
}

func (a *App) ghBridgeCommands(root *cobra.Command) {
	gh := &cobra.Command{Use: "gh", Short: "Bridge Silt tasks with GitHub Issues, PRs, comments, and Actions CI/CD (via gh CLI)"}
	root.AddCommand(gh)

	// 1. siltpm gh status — repo, open PRs, and latest CI runs in one shot.
	a.projectCommand(gh, "status", "Show linked GitHub repo, current PR, and latest Actions CI runs", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		repoRaw, err := runGH(c.Context(), p.Root, 15*time.Second, "repo", "view", "--json", "nameWithOwner,defaultBranchRef,url")
		if err != nil {
			return err
		}
		var repo map[string]any
		_ = json.Unmarshal(repoRaw, &repo)
		runsRaw, _ := runGH(c.Context(), p.Root, 15*time.Second, "run", "list", "--limit", "5", "--json", "databaseId,workflowName,headBranch,status,conclusion,displayTitle")
		var runs []map[string]any
		_ = json.Unmarshal(runsRaw, &runs)
		prsRaw, _ := runGH(c.Context(), p.Root, 15*time.Second, "pr", "list", "--limit", "5", "--json", "number,title,headRefName,isDraft,url")
		var prs []map[string]any
		_ = json.Unmarshal(prsRaw, &prs)
		out := map[string]any{"repo": repo, "prs": prs, "runs": runs}
		name, _ := repo["nameWithOwner"].(string)
		return a.out(out, "GitHub %s · %d open PR(s) · %d recent CI run(s)", name, len(prs), len(runs))
	})

	// 2. siltpm gh runs — inspect GitHub Actions CI/CD workflow runs.
	runsCmd := a.projectCommand(gh, "runs", "List recent GitHub Actions CI/CD workflow runs", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		limit, _ := c.Flags().GetInt("limit")
		raw, err := runGH(c.Context(), p.Root, 20*time.Second, "run", "list", "--limit", strconv.Itoa(limit), "--json", "databaseId,workflowName,headBranch,headSha,status,conclusion,displayTitle,createdAt")
		if err != nil {
			return err
		}
		var runs []map[string]any
		if err := json.Unmarshal(raw, &runs); err != nil {
			return err
		}
		var lines []string
		for _, r := range runs {
			sha, _ := r["headSha"].(string)
			if len(sha) > 7 {
				sha = sha[:7]
			}
			concl, _ := r["conclusion"].(string)
			if concl == "" {
				concl, _ = r["status"].(string)
			}
			lines = append(lines, fmt.Sprintf("%-10s %-10s %-12s %s  %s", concl, r["workflowName"], r["headBranch"], sha, r["displayTitle"]))
		}
		return a.out(runs, "%s", strings.Join(lines, "\n"))
	})
	runsCmd.Flags().Int("limit", 10, "Maximum workflow runs to return")

	// 3. siltpm gh issues [--state open|closed|all] [--label L] [--import]
	issuesCmd := a.projectCommand(gh, "issues", "List GitHub issues (pass --import to sync them into Silt tasks idempotently)", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		state, _ := c.Flags().GetString("state")
		label, _ := c.Flags().GetString("label")
		limit, _ := c.Flags().GetInt("limit")
		doImport, _ := c.Flags().GetBool("import")
		args := []string{"issue", "list", "--state", state, "--limit", strconv.Itoa(limit), "--json", "number,title,state,url,labels"}
		if label != "" {
			args = append(args, "--label", label)
		}
		raw, err := runGH(c.Context(), p.Root, 20*time.Second, args...)
		if err != nil {
			return err
		}
		var issues []ghIssue
		if err := json.Unmarshal(raw, &issues); err != nil {
			return err
		}
		if doImport {
			added, skipped := importGHIssuesIntoProject(p, issues)
			if added > 0 {
				if err := a.save(p, fmt.Sprintf("Imported %d GitHub issue(s)", added), nil); err != nil {
					return err
				}
			}
			return a.out(map[string]any{"added": added, "skipped": skipped, "total": len(issues)}, "Imported %d issue(s) (%d already tracked)", added, skipped)
		}
		var lines []string
		for _, iss := range issues {
			lines = append(lines, fmt.Sprintf("#%-5d %-7s %s", iss.Number, iss.State, iss.Title))
		}
		return a.out(issues, "%s", strings.Join(lines, "\n"))
	})
	issuesCmd.Flags().String("state", "open", "Filter by state: open, closed, or all")
	issuesCmd.Flags().String("label", "", "Filter by GitHub label")
	issuesCmd.Flags().Int("limit", 30, "Maximum issues to fetch")
	issuesCmd.Flags().Bool("import", false, "Import issues into Silt tasks idempotently (tagged gh:#N)")

	// 4. siltpm gh comment NUMBER BODY --yes — post comment on an issue or PR.
	commentCmd := a.projectCommand(gh, "comment NUMBER BODY", "Post a comment on a GitHub issue or pull request (requires --yes)", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		yes, _ := c.Flags().GetBool("yes")
		if !yes {
			return fail(5, "pass --yes to post a comment to GitHub #%s", args[0])
		}
		if _, err := runGH(c.Context(), p.Root, 20*time.Second, "issue", "comment", args[0], "--body", args[1]); err != nil {
			return err
		}
		return a.out(map[string]any{"number": args[0], "commented": true}, "Posted comment on #%s", args[0])
	})
	commentCmd.Flags().Bool("yes", false, "Confirm posting comment to GitHub")

	// 5. siltpm gh pr — list, view, checks, create.
	prGrp := &cobra.Command{Use: "pr", Short: "Inspect CI checks, view comments, or open GitHub pull requests"}
	gh.AddCommand(prGrp)

	a.projectCommand(prGrp, "list", "List open GitHub pull requests", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		raw, err := runGH(c.Context(), p.Root, 20*time.Second, "pr", "list", "--json", "number,title,headRefName,baseRefName,isDraft,reviewDecision,url")
		if err != nil {
			return err
		}
		var prs []map[string]any
		if err := json.Unmarshal(raw, &prs); err != nil {
			return err
		}
		var lines []string
		for _, pr := range prs {
			lines = append(lines, fmt.Sprintf("#%-5v %-12v %s -> %s  %s", pr["number"], pr["reviewDecision"], pr["headRefName"], pr["baseRefName"], pr["title"]))
		}
		return a.out(prs, "%s", strings.Join(lines, "\n"))
	})

	a.projectCommand(prGrp, "view [NUMBER]", "View pull request details and recent comments", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		ghArgs := []string{"pr", "view"}
		if len(args) == 1 {
			ghArgs = append(ghArgs, args[0])
		}
		ghArgs = append(ghArgs, "--json", "number,title,state,url,body,reviewDecision,mergeable,comments,statusCheckRollup")
		raw, err := runGH(c.Context(), p.Root, 20*time.Second, ghArgs...)
		if err != nil {
			return err
		}
		var data map[string]any
		if err := json.Unmarshal(raw, &data); err != nil {
			return err
		}
		return a.out(data, "PR #%v (%v): %v\n%v", data["number"], data["state"], data["title"], data["url"])
	})

	a.projectCommand(prGrp, "checks [NUMBER]", "Verify CI/CD checks on a PR (exits 7 if any check failed)", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		ghArgs := []string{"pr", "view"}
		if len(args) == 1 {
			ghArgs = append(ghArgs, args[0])
		}
		ghArgs = append(ghArgs, "--json", "number,statusCheckRollup")
		raw, err := runGH(c.Context(), p.Root, 20*time.Second, ghArgs...)
		if err != nil {
			return err
		}
		var data struct {
			Number int `json:"number"`
			Checks []struct {
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
			} `json:"statusCheckRollup"`
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			return err
		}
		failed := 0
		pending := 0
		var lines []string
		for _, ch := range data.Checks {
			if strings.EqualFold(ch.Conclusion, "FAILURE") || strings.EqualFold(ch.Conclusion, "CANCELLED") || strings.EqualFold(ch.Conclusion, "TIMED_OUT") || strings.EqualFold(ch.Conclusion, "ACTION_REQUIRED") {
				failed++
			} else if !strings.EqualFold(ch.Status, "COMPLETED") {
				pending++
			}
			lines = append(lines, fmt.Sprintf("%-10s %-10s %s", ch.Status, ch.Conclusion, ch.Name))
		}
		res := map[string]any{"pr": data.Number, "checks": data.Checks, "failed": failed, "pending": pending}
		if failed > 0 {
			return fail(7, "PR #%d has %d failing CI check(s):\n%s", data.Number, failed, strings.Join(lines, "\n"))
		}
		return a.out(res, "PR #%d CI checks: %d total, %d pending, 0 failed", data.Number, len(data.Checks), pending)
	})

	createPR := a.projectCommand(prGrp, "create", "Create a GitHub pull request (requires --yes)", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		title, _ := c.Flags().GetString("title")
		body, _ := c.Flags().GetString("body")
		base, _ := c.Flags().GetString("base")
		draft, _ := c.Flags().GetBool("draft")
		yes, _ := c.Flags().GetBool("yes")
		if strings.TrimSpace(title) == "" {
			return fail(2, "--title is required")
		}
		if !yes {
			return fail(5, "pass --yes to open a GitHub pull request")
		}
		ghArgs := []string{"pr", "create", "--title", title, "--body", body}
		if base != "" {
			ghArgs = append(ghArgs, "--base", base)
		}
		if draft {
			ghArgs = append(ghArgs, "--draft")
		}
		raw, err := runGH(c.Context(), p.Root, 30*time.Second, ghArgs...)
		if err != nil {
			return err
		}
		url := strings.TrimSpace(string(raw))
		return a.out(map[string]any{"url": url, "title": title, "draft": draft}, "Opened PR: %s", url)
	})
	createPR.Flags().String("title", "", "Pull request title")
	createPR.Flags().String("body", "", "Pull request description")
	createPR.Flags().String("base", "", "Base branch (default: repo default)")
	createPR.Flags().Bool("draft", false, "Open as draft PR")
	createPR.Flags().Bool("yes", false, "Confirm opening the pull request on GitHub")

	// 6. siltpm gh issue create TITLE --yes
	issueGrp := &cobra.Command{Use: "issue", Short: "Create or comment on GitHub issues"}
	gh.AddCommand(issueGrp)
	createIssue := a.projectCommand(issueGrp, "create TITLE", "Create a GitHub issue (requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		body, _ := c.Flags().GetString("body")
		label, _ := c.Flags().GetString("label")
		yes, _ := c.Flags().GetBool("yes")
		if !yes {
			return fail(5, "pass --yes to create a GitHub issue")
		}
		ghArgs := []string{"issue", "create", "--title", args[0], "--body", body}
		if label != "" {
			ghArgs = append(ghArgs, "--label", label)
		}
		raw, err := runGH(c.Context(), p.Root, 30*time.Second, ghArgs...)
		if err != nil {
			return err
		}
		url := strings.TrimSpace(string(raw))
		return a.out(map[string]any{"url": url, "title": args[0]}, "Created issue: %s", url)
	})
	createIssue.Flags().String("body", "", "Issue description")
	createIssue.Flags().String("label", "", "Issue label")
	createIssue.Flags().Bool("yes", false, "Confirm creating the issue on GitHub")

	a.githubOpsCommands(root, gh, prGrp, issueGrp)
}
