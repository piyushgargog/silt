package siltpm

import (
	"encoding/json"
	"github.com/piyushgargog/silt/internal/tagref"
	"github.com/spf13/cobra"
	"strings"
)

func (a *App) transferTags(p *Project, c *cobra.Command, args []string, remote string) error {
	if len(args) > 1 {
		return fail(2, "--tags does not take a lane")
	}
	push := c.Name() == "push"
	network := strings.HasPrefix(remote, "https://")
	var added int
	transfer := func() error {
		local, err := loadTags(p.Root)
		if err != nil {
			return err
		}
		remoteTags := tagSet{}
		var h endpoint
		if network {
			h, err = configured()
			if err != nil {
				return err
			}
			h.server = strings.TrimRight(remote, "/")
			code, data, e := h.vcsDo("GET", h.vcsURL(p.ID, "tags"), "", nil)
			if e != nil {
				return e
			}
			if code != 200 {
				return fail(5, "remote tag list failed (%d)", code)
			}
			var list []tagref.Tag
			if json.Unmarshal(data, &list) != nil || list == nil {
				return fail(7, "invalid remote tag list")
			}
			for _, t := range list {
				if t.Validate() != nil || remoteTags[t.Name].Name != "" {
					return fail(7, "invalid remote tag")
				}
				remoteTags[t.Name] = t
			}
		} else {
			remoteTags, err = loadTags(remote)
			if err != nil {
				return err
			}
		}
		src, dst, from, to := local, remoteTags, p.Root, remote
		if !push {
			src, dst, from, to = remoteTags, local, remote, p.Root
		}
		changes := []tagref.Tag{}
		for _, t := range src.ordered() {
			if existing, ok := dst[t.Name]; ok {
				if t != existing {
					return fail(4, "tag %s differs, refusing to overwrite", t.Name)
				}
				continue
			}
			if !network || !push {
				lane, e := vcsHead(to)
				if e != nil {
					return e
				}
				if lane == t.Name || vcsBranchTip(to, t.Name) != "" {
					return fail(4, "tag %s conflicts with a lane", t.Name)
				}
			}
			changes = append(changes, t)
		}
		if len(changes) == 0 {
			return nil
		}
		copied := map[string]bool{}
		for _, t := range changes {
			if !copied[t.Snapshot] {
				switch {
				case !network:
					_, _, _, err = vcsCopyObjects(from, to, t.Snapshot, nil)
				case push:
					_, _, _, err = uploadHistory(p.Root, p.ID, h, t.Snapshot, "")
				default:
					_, _, _, err = fetchHistory(p.Root, p.ID, h, t.Snapshot, nil)
				}
				if err != nil {
					return err
				}
				copied[t.Snapshot] = true
			}
			dst[t.Name] = t
		}
		if network && push {
			data, e := json.Marshal(changes)
			if e != nil {
				return e
			}
			code, _, e := h.vcsDo("PUT", h.vcsURL(p.ID, "tags"), "application/json", data)
			if e != nil {
				return e
			}
			if code == 409 {
				return fail(4, "remote tags changed, retry after inspection")
			}
			if code != 204 {
				return fail(5, "remote tag update failed (%d)", code)
			}
		} else if err = dst.save(to); err != nil {
			return err
		}
		added = len(changes)
		vcsAppendOp(p.Root, vcsOp{Action: c.Name() + "-tags", Details: strings.Join(args, " ")})
		return nil
	}
	err := vcsWithLock(p.Root, func() error {
		if network || !push {
			return transfer()
		}
		if samePath(p.Root, remote) {
			return fail(4, "remote points to this project")
		}
		return vcsWithLock(remote, transfer)
	})
	if err != nil {
		return err
	}
	return a.out(map[string]any{"operation": c.Name(), "tags": added}, "%s · %d new tag(s)", c.Name(), added)
}
