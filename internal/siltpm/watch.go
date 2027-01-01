package siltpm

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func (a *App) watchCommands(root *cobra.Command) {
	cmd := a.projectCommand(root, "watch", "Stream live revision events from siltpmd (SSE)", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Remote == nil {
			return fail(4, "project is not linked to a team server yet (use siltpm sync --publish)")
		}
		h, err := configured()
		if err != nil {
			return err
		}
		autoSync, _ := c.Flags().GetBool("auto-sync")
		client := &http.Client{Timeout: 0, CheckRedirect: h.client.CheckRedirect}
		url := fmt.Sprintf("%s/v1/projects/%s/events?after=%d", h.server, p.ID, p.Remote.Revision)
		req, err := http.NewRequestWithContext(c.Context(), "GET", url, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+h.token)
		res, err := client.Do(req)
		if err != nil {
			return fail(6, "cannot connect to event stream: %v", err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return fail(5, "event stream denied (%d)", res.StatusCode)
		}
		fmt.Fprintf(c.OutOrStdout(), "Watching %s (%s) — Ctrl+C to stop\n", p.Name, h.server)
		scanner := bufio.NewScanner(res.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			payload := strings.TrimPrefix(line, "data: ")
			fmt.Fprintf(c.OutOrStdout(), "%s  %s\n", time.Now().Format("15:04:05"), payload)
			if autoSync {
				if cur, err := a.resolve(); err == nil {
					if err = a.synchronize(cur, h, false, false, "", 0); err != nil {
						fmt.Fprintf(c.ErrOrStderr(), "auto-sync: %v\n", err)
					}
				}
			}
		}
		if err := scanner.Err(); err != nil && c.Context().Err() == nil && err != context.Canceled {
			return fail(6, "event stream ended: %v", err)
		}
		return nil
	})
	cmd.Flags().Bool("auto-sync", false, "Automatically run siltpm sync when remote events arrive")
}
