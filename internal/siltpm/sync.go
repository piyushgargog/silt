package siltpm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

type endpoint struct {
	server, token string
	client        *http.Client
}

func configured() (endpoint, error) {
	server := strings.TrimRight(os.Getenv("SILTPM_SERVER"), "/")
	token := os.Getenv("SILTPM_TOKEN")
	u, e := url.Parse(server)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || token == "" {
		return endpoint{}, fail(6, "set SILTPM_SERVER to a trusted HTTPS server and SILTPM_TOKEN to your short-lived ID token")
	}
	return endpoint{server, token, &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (h endpoint) call(id string, rev int64, put *Snapshot) (Snapshot, int64, error) {
	var empty Snapshot
	if uuid.Validate(id) != nil {
		return empty, 0, fmt.Errorf("invalid project ID")
	}
	method := "GET"
	var body []byte
	if put != nil {
		method = "PUT"
		var err error
		body, err = json.Marshal(put)
		if err != nil || len(body) > snapshotLimit {
			return empty, 0, fmt.Errorf("invalid snapshot size")
		}
	}
	req, e := http.NewRequest(method, h.server+"/v1/projects/"+id, bytes.NewReader(body))
	if e != nil {
		return empty, 0, e
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	if put != nil {
		req.Header.Set("If-Match", strconv.Quote(strconv.FormatInt(rev, 10)))
		req.Header.Set("Content-Type", "application/json")
	}
	res, e := h.client.Do(req)
	if e != nil {
		return empty, 0, fail(6, "team service unavailable: %v", e)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 401, 403:
		return empty, 0, fail(5, "team access denied")
	case 412:
		return empty, 0, fail(4, "remote changed, sync again")
	case 404:
		return empty, 0, fail(3, "remote project missing")
	}
	v, e := strconv.ParseInt(strings.Trim(res.Header.Get("ETag"), "\""), 10, 64)
	if e != nil || v < 1 {
		return empty, 0, fail(6, "unexpected team response %d", res.StatusCode)
	}
	if put != nil && res.StatusCode == 204 && v == rev+1 {
		return *put, v, nil
	}
	if put != nil || res.StatusCode != 200 {
		return empty, 0, fail(6, "unexpected response %d", res.StatusCode)
	}
	s, e := DecodeSnapshot(res.Body)
	if e != nil || s.ID != id {
		return empty, 0, fmt.Errorf("invalid team snapshot")
	}
	return s, v, nil
}
func (a *App) synchronize(p *Project, h endpoint, publish, preview bool, take string, expected int64, picks ...string) error {
	choices := map[string]string{}
	for _, pick := range picks {
		field, side, ok := strings.Cut(pick, "=")
		if !ok || field == "" || choices[field] != "" || (side != "local" && side != "remote") {
			return fail(2, "expected unique --field T1.Title=local or remote")
		}
		choices[field] = side
	}
	if p.Remote == nil && (len(picks) > 0 || take != "") {
		return fail(4, "no team revision to resolve")
	}
	for _, t := range p.Tasks {
		if t.held() || t.Run != "" && t.State != "done" {
			return fail(4, "finish or release local work on %s before syncing", t.ID)
		}
	}
	local, e := snapshot(p)
	if e != nil {
		return e
	}
	if p.Remote == nil {
		if !publish {
			return fail(5, "inspect siltpm export before the first sync --publish")
		}
		if preview {
			return a.out(local, "Publish %s with %d tasks and %d nonprivate entries", p.Name, len(p.Tasks), len(local.Entries))
		}
		_, rev, e := h.call(p.ID, 0, &local)
		if e != nil {
			if conflict, ok := e.(problem); !ok || conflict.Code != 4 {
				return e
			}
			existing, n, err := h.call(p.ID, 0, nil)
			if err != nil {
				return err
			}
			if !sameSnapshot(local, existing) {
				return e
			}
			rev = n
		}
		p.Remote = &Remote{h.server, rev, local, time.Now()}
		return a.change(p, "Published "+p.ID, p.ID)
	}
	if p.Remote.Server != h.server {
		return fail(5, "configured server differs from linked server")
	}
	remote, rev, e := h.call(p.ID, 0, nil)
	if e != nil {
		return e
	}
	if rev < p.Remote.Revision {
		return fail(4, "remote history moved backwards")
	}
	if (take != "" || len(picks) > 0) && (expected != rev || !slices.Contains([]string{"", "local", "remote"}, take)) {
		return fail(4, "choose --take local or remote and specify current --revision %d", rev)
	}
	plan := mergePlan{take: take, choices: choices}
	merged, e := plan.merge(p.Remote.Base, local, remote)
	if e != nil {
		return e
	}
	for field := range choices {
		if !slices.ContainsFunc(plan.conflicts, func(d Difference) bool { return d.Field == field }) {
			return fail(4, "no conflict for %s at revision %d", field, rev)
		}
	}
	if preview && len(plan.conflicts) > 0 {
		b, _ := json.MarshalIndent(plan.conflicts, "", "  ")
		return a.out(map[string]any{"revision": rev, "conflicts": plan.conflicts, "merged": merged}, "Revision %d\n%s", rev, b)
	}
	if slices.ContainsFunc(plan.conflicts, func(d Difference) bool { return plan.choice(d.Field) == "" }) {
		b, _ := json.MarshalIndent(plan.conflicts, "", "  ")
		return fail(4, "conflict at remote revision %d. Resolve with siltpm resolve --revision %d --take local|remote\n%s", rev, rev, b)
	}
	shared := align(remote, merged)
	if preview {
		return a.out(shared, "Preview · %d tasks, %d entries, %d conflicts · remote revision %d", len(shared.Tasks), len(shared.Entries), len(plan.conflicts), rev)
	}
	if !sameSnapshot(remote, shared) {
		_, rev, e = h.call(p.ID, rev, &shared)
		if e != nil {
			if prob, ok := e.(problem); ok && prob.Code == 6 {
				if opID, qerr := a.queueOutbox(p.ID, rev, shared); qerr == nil {
					return fail(6, "team service unavailable; queued offline operation %s for next sync", opID)
				}
			}
			return e
		}
	} else if sameSnapshot(local, merged) && p.Remote.Revision == rev {
		// Replay any previously queued outbox operations idempotently.
		if pending, err := a.pendingOutbox(p.ID); err == nil {
			for _, op := range pending {
				res, serr := h.submitOp(p.ID, op.OpID, op.BaseRev, op.Body)
				if serr != nil {
					return serr
				}
				_ = a.markOutbox(op.OpID, res.Status)
				if res.Status == "conflict" {
					return fail(4, "queued operation %s conflicted (server conflict %s at rev %d)", op.OpID, res.ConflictID, res.CurrentRev)
				}
				if res.ResultRev > rev {
					rev = res.ResultRev
				}
			}
		}
		return a.out(rev, "Up to date · revision %d", rev)
	}
	next, e := merged.project()
	if e != nil {
		return e
	}
	next.Revision = p.Revision
	next.Root = p.Root
	next.Commands = p.Commands
	next.Repos = p.Repos
	next.Sessions = p.Sessions
	next.Routines = p.Routines
	next.Policy = p.Policy
	next.external = p.external
	for _, entry := range p.Entries {
		if entry.Private {
			next.Entries = append(next.Entries, entry)
		}
	}
	for _, t := range next.Tasks {
		if prior := p.task(t.UID); prior != nil && prior.State == "done" && t.State == "done" {
			t.Run = prior.Run
		}
	}
	next.Remote = &Remote{h.server, rev, merged, time.Now()}
	summary := fmt.Sprintf("Synced revision %d", rev)
	if len(plan.conflicts) > 0 {
		b, _ := json.Marshal(plan.conflicts)
		summary += " · chose " + take + " " + string(b)
	}
	return a.change(next, summary, rev)
}
func sameSnapshot(a, b Snapshot) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}
func (a *App) syncCommands(root *cobra.Command) {
	a.projectCommand(root, "assign TASK PERSON", "Assign a person to a task, or use - to clear", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		t := p.task(args[0])
		if t == nil {
			return fail(3, "unknown task")
		}
		if err := t.writable(a.token); err != nil {
			return err
		}
		t.Assignee = strings.TrimPrefix(args[1], "@")
		if t.Assignee == "-" {
			t.Assignee = ""
		}
		return a.change(p, t.ID+" assignee · "+t.Assignee, t)
	})
	for _, name := range []string{"sync", "resolve"} {
		c := a.projectCommand(root, name, "Exchange shared project changes with the configured server", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
			h, e := configured()
			if e != nil {
				return e
			}
			publish, _ := c.Flags().GetBool("publish")
			preview, _ := c.Flags().GetBool("dry-run")
			take, _ := c.Flags().GetString("take")
			rev, _ := c.Flags().GetInt64("revision")
			picks, _ := c.Flags().GetStringArray("field")
			if c.Name() == "resolve" && take == "" && len(picks) == 0 {
				return fmt.Errorf("specify --take local|remote and --revision")
			}
			return a.synchronize(p, h, publish, preview, take, rev, picks...)
		})
		c.Flags().Bool("dry-run", false, "Preview only")
		if name == "sync" {
			c.Flags().Bool("publish", false, "Create a shared project with all nonprivate entries")
		} else {
			c.Flags().StringArray("field", nil, "Resolve a conflict, e.g. T1.Title=remote (repeatable)")
			c.Flags().String("take", "", "Resolve conflicting fields with local or remote values")
			c.Flags().Int64("revision", 0, "Remote revision inspected")
		}
	}
	root.AddCommand(&cobra.Command{Use: "join PROJECT_UUID", Short: "Download an authorized team project without local commands", Args: cobra.ExactArgs(1), RunE: func(c *cobra.Command, args []string) error {
		h, e := configured()
		if e != nil {
			return e
		}
		b, rev, e := h.call(args[0], 0, nil)
		if e != nil {
			return e
		}
		p, e := b.project()
		if e != nil {
			return e
		}
		p.Remote = &Remote{h.server, rev, b, time.Now()}
		return a.change(p, "Joined "+p.Name, p.ID)
	}})
}
