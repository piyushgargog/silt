package siltpm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

type OutboxEntry struct {
	OpID    string `json:"op_id"`
	Project string `json:"project"`
	BaseRev int64  `json:"base_rev"`
	Body    string `json:"body,omitempty"`
	State   string `json:"state"`
	Created string `json:"created"`
}

func (a *App) queueOutbox(projectID string, baseRev int64, snap Snapshot) (string, error) {
	body, err := json.Marshal(snap)
	if err != nil || len(body) > snapshotLimit {
		return "", fmt.Errorf("invalid snapshot size")
	}
	opID := uuid.NewString()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = a.db.Exec("INSERT INTO outbox(op_id,project,base_rev,body,state,created) VALUES (?,?,?,?,'pending',?)", opID, projectID, baseRev, string(body), now)
	return opID, err
}

func (a *App) pendingOutbox(projectID string) ([]OutboxEntry, error) {
	rows, err := a.db.Query("SELECT op_id,project,base_rev,body,state,created FROM outbox WHERE project=? AND state='pending' ORDER BY created ASC", projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OutboxEntry{}
	for rows.Next() {
		var e OutboxEntry
		if err = rows.Scan(&e.OpID, &e.Project, &e.BaseRev, &e.Body, &e.State, &e.Created); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (a *App) markOutbox(opID, state string) error {
	_, err := a.db.Exec("UPDATE outbox SET state=? WHERE op_id=?", state, opID)
	return err
}

type opResult struct {
	OpID         string `json:"op_id"`
	Status       string `json:"status"`
	ResultRev    int64  `json:"result_rev"`
	ConflictID   string `json:"conflict_id,omitempty"`
	CurrentRev   int64  `json:"current_rev,omitempty"`
	Deduplicated bool   `json:"deduplicated"`
}

func (h endpoint) submitOp(projectID, opID string, baseRev int64, rawBody string) (opResult, error) {
	var out opResult
	if uuid.Validate(projectID) != nil || uuid.Validate(opID) != nil {
		return out, fmt.Errorf("invalid project or operation ID")
	}
	payload, err := json.Marshal(map[string]any{
		"op_id":    opID,
		"base_rev": baseRev,
		"snapshot": json.RawMessage(rawBody),
	})
	if err != nil {
		return out, err
	}
	req, err := http.NewRequest("POST", h.server+"/v1/projects/"+projectID+"/operations", bytes.NewReader(payload))
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := h.client.Do(req)
	if err != nil {
		return out, fail(6, "team service unavailable: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode == 401 || res.StatusCode == 403 {
		return out, fail(5, "team access denied")
	}
	if res.StatusCode != 200 && res.StatusCode != 409 {
		return out, fail(6, "unexpected operation response %d", res.StatusCode)
	}
	if err = json.NewDecoder(res.Body).Decode(&out); err != nil {
		return out, err
	}
	return out, nil
}

func (a *App) outboxCommands(root *cobra.Command) {
	a.projectCommand(root, "outbox", "List queued offline sync operations for this project", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		rows, err := a.db.Query("SELECT op_id,project,base_rev,state,created FROM outbox WHERE project=? ORDER BY created DESC LIMIT 50", p.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		list := []OutboxEntry{}
		lines := []string{}
		for rows.Next() {
			var e OutboxEntry
			if err = rows.Scan(&e.OpID, &e.Project, &e.BaseRev, &e.State, &e.Created); err != nil {
				return err
			}
			list = append(list, e)
			lines = append(lines, fmt.Sprintf("%s  base=%d  %-9s  %s", e.OpID, e.BaseRev, e.State, e.Created))
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if len(lines) == 0 {
			lines = append(lines, "No queued sync operations")
		}
		return a.out(list, "%s", strings.Join(lines, "\n"))
	})
}
