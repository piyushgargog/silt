package siltpm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

func hasMention(body, who string) bool {
	for _, field := range strings.Fields(body) {
		if strings.EqualFold(strings.Trim(field, ".,:;!?()[]{}<>，。！？"), "@"+who) {
			return true
		}
	}
	return false
}

func (a *App) teamInbox(root *cobra.Command) {
	cmd := &cobra.Command{Use: "inbox PERSON", Short: "Show assignments, reviews and shared mentions across projects", Args: cobra.ExactArgs(1), RunE: func(c *cobra.Command, args []string) error {
		who := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(args[0]), "@"))
		if who == "" {
			return fail(2, "person required")
		}
		kind, _ := c.Flags().GetString("kind")
		if !slices.Contains([]string{"all", "assignments", "reviews", "blocked", "mentions"}, kind) {
			return fail(2, "choose all, assignments, reviews, blocked or mentions")
		}
		sprint, _ := c.Flags().GetString("sprint")
		unread, _ := c.Flags().GetBool("unread")
		mark, _ := c.Flags().GetBool("mark-read")
		path := filepath.Join(a.home, "inbox-"+digest([]byte(who))+".json")
		if mark {
			lock, e := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
			if e != nil {
				return e
			}
			defer lock.Close()
			ok, e := tryVCSLock(lock)
			if e != nil {
				return e
			}
			if !ok {
				return fail(4, "inbox is being updated")
			}
		}
		seen := map[string]bool{}
		if mark || unread {
			b, e := os.ReadFile(path)
			if e == nil {
				if json.Unmarshal(b, &seen) != nil || seen == nil {
					return fail(7, "invalid inbox read state")
				}
			} else if !os.IsNotExist(e) {
				return e
			}
		}
		ps, e := a.projects()
		if e != nil {
			return e
		}
		lines := []string{}
		add := func(id, line string) {
			key := digest([]byte(id + "\x00" + line))
			if unread && seen[key] {
				return
			}
			lines = append(lines, line)
			if mark {
				seen[key] = true
			}
		}
		found := a.project == ""
		for _, p := range ps {
			if a.project != "" && !strings.EqualFold(a.project, p.Name) && a.project != p.ID {
				continue
			}
			found = true
			if p.State != "active" {
				continue
			}
			if kind != "mentions" {
				for _, t := range p.Tasks {
					if t.Deleted != nil || t.State == "done" || !strings.EqualFold(t.Assignee, who) || sprint != "" && t.Sprint != sprint {
						continue
					}
					state := p.status(t)
					reason := p.blocked(t)
					if kind == "blocked" && reason == "" || kind == "reviews" && state != "review" && state != "verified" {
						continue
					}
					line := p.Name + "/" + t.ID + " " + state + " " + t.Title
					if reason != "" {
						line += " (" + reason + ")"
					}
					add(p.ID+"/"+t.UID+"/"+t.Run, line)
				}
			}
			if kind == "mentions" || kind == "all" {
				for _, v := range p.Entries {
					if v.Private || v.Kind != "comment" || !hasMention(v.Body, who) {
						continue
					}
					if sprint != "" {
						t := p.task(v.Task)
						if t == nil || t.Sprint != sprint {
							continue
						}
					}
					add(p.ID+"/"+v.ID, p.Name+"/"+v.Task+" "+v.Body)
				}
			}
		}
		if !found {
			return fail(3, "unknown project")
		}
		if mark {
			b, e := json.Marshal(seen)
			if e != nil {
				return e
			}
			if e = vcsWriteAtomic(path, b, 0600); e != nil {
				return e
			}
		}
		return a.out(lines, "%s", strings.Join(lines, "\n"))
	}}
	cmd.Flags().String("kind", "all", "all, assignments, reviews, blocked or mentions")
	cmd.Flags().String("sprint", "", "Filter by task sprint")
	cmd.Flags().Bool("unread", false, "Only new or changed items")
	cmd.Flags().Bool("mark-read", false, "Remember the displayed items on this device")
	root.AddCommand(cmd)
}
