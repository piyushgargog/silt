package siltpm

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
)

func (h endpoint) vcsURL(projectID, rel string) string {
	return h.server + "/v1/projects/" + projectID + "/vcs/" + rel
}

func (h endpoint) vcsDo(method, fullURL, contentType string, body []byte) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, fullURL, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := h.client.Do(req)
	if err != nil {
		return 0, nil, fail(6, "team VCS unavailable: %v", err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 20<<20))
	return res.StatusCode, data, err
}

func vcsHTTPError(status int, action string) error {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return fail(5, "%s (%d)", action, status)
	}
	if status == http.StatusConflict || status == http.StatusPreconditionFailed {
		return fail(4, "%s (%d)", action, status)
	}
	return fail(6, "%s (%d)", action, status)
}

func vcsPushHTTP(root, projectID, branch string, h endpoint, force bool) (vcsSnapshot, int, int, error) {
	tipID := vcsBranchTip(root, branch)
	if tipID == "" {
		return vcsSnapshot{}, 0, 0, fail(3, "lane %q has no snapshots", branch)
	}
	code, data, err := h.vcsDo("GET", h.vcsURL(projectID, "refs/"+branch), "", nil)
	if err != nil {
		return vcsSnapshot{}, 0, 0, err
	}
	remoteTip := ""
	if code == 200 {
		var r struct {
			SnapID string `json:"snap_id"`
		}
		_ = json.Unmarshal(data, &r)
		remoteTip = r.SnapID
	} else if code != 404 {
		return vcsSnapshot{}, 0, 0, vcsHTTPError(code, "remote ref check failed")
	}
	if remoteTip != "" && remoteTip != tipID && !force && !vcsIsAncestor(root, remoteTip, tipID) {
		return vcsSnapshot{}, 0, 0, fail(4, "non-fast-forward remote ref %s=%s; pull first or pass --force", branch, remoteTip)
	}
	tipSnap, snaps, blobs, err := uploadHistory(root, projectID, h, tipID, remoteTip)
	if err != nil {
		return tipSnap, snaps, blobs, err
	}
	refBody, _ := json.Marshal(map[string]string{"snap_id": tipID, "expect": remoteTip})
	sc, _, err := h.vcsDo("PUT", h.vcsURL(projectID, "refs/"+branch), "application/json", refBody)
	if err != nil {
		return tipSnap, snaps, blobs, err
	}
	if sc != 200 {
		return tipSnap, snaps, blobs, fail(4, "remote ref update failed (%d)", sc)
	}
	return tipSnap, snaps, blobs, nil
}

func uploadHistory(root, projectID string, h endpoint, tipID, remoteTip string) (vcsSnapshot, int, int, error) {
	seen := map[string]bool{}
	queue := []string{tipID}
	snaps, blobs := 0, 0
	var tipSnap vcsSnapshot
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == "" || seen[cur] || cur == remoteTip {
			continue
		}
		seen[cur] = true
		snap, err := vcsLoadSnapshot(root, cur)
		if err != nil {
			return vcsSnapshot{}, snaps, blobs, err
		}
		if cur == tipID {
			tipSnap = snap
		}
		uploaded := map[string]bool{}
		for _, hash := range snap.Tree {
			if _, e := hex.DecodeString(hash); len(hash) != 64 || e != nil {
				return tipSnap, snaps, blobs, fail(7, "invalid blob ID")
			}
			if uploaded[hash] {
				continue
			}
			// Skip uploading blobs the remote already stores (HEAD probe saves bandwidth).
			if hc, _, herr := h.vcsDo("HEAD", h.vcsURL(projectID, "blobs/"+hash), "", nil); herr == nil && hc == 200 {
				uploaded[hash] = true
				continue
			}
			raw, err := os.ReadFile(filepath.Join(vcsDir(root), "objects", hash[:2], hash[2:]))
			if err != nil {
				if os.IsNotExist(err) {
					plain, perr := vcsReadBlob(root, hash)
					if perr != nil {
						return vcsSnapshot{}, snaps, blobs, fmt.Errorf("missing local blob %s: %w", hash, err)
					}
					gz, gerr := gzipBytes(plain)
					if gerr != nil {
						return vcsSnapshot{}, snaps, blobs, gerr
					}
					raw = gz
				} else {
					return vcsSnapshot{}, snaps, blobs, err
				}
			}
			sc, _, err := h.vcsDo("PUT", h.vcsURL(projectID, "blobs/"+hash), "application/octet-stream", raw)
			if err != nil {
				return vcsSnapshot{}, snaps, blobs, err
			}
			if sc != 204 {
				return vcsSnapshot{}, snaps, blobs, vcsHTTPError(sc, "blob upload failed")
			}
			uploaded[hash] = true
			blobs++
		}
		snapRaw, _ := json.Marshal(snap)
		sc, _, err := h.vcsDo("PUT", h.vcsURL(projectID, "snapshots/"+snap.ID), "application/json", snapRaw)
		if err != nil {
			return vcsSnapshot{}, snaps, blobs, err
		}
		if sc != 204 {
			return vcsSnapshot{}, snaps, blobs, vcsHTTPError(sc, "snapshot upload failed")
		}
		snaps++
		queue = append(queue, snap.allParents()...)
	}
	if tipSnap.ID == "" {
		tipSnap, _ = vcsLoadSnapshot(root, tipID)
	}
	return tipSnap, snaps, blobs, nil
}

func vcsPullHTTP(root, projectID, branch string, h endpoint, force bool, sparse []string) (vcsSnapshot, int, int, error) {
	if err := vcsInit(root); err != nil {
		return vcsSnapshot{}, 0, 0, err
	}
	code, data, err := h.vcsDo("GET", h.vcsURL(projectID, "refs/"+branch), "", nil)
	if err != nil {
		return vcsSnapshot{}, 0, 0, err
	}
	if code == 404 {
		return vcsSnapshot{}, 0, 0, fail(3, "remote lane %q not found", branch)
	}
	if code != 200 {
		return vcsSnapshot{}, 0, 0, vcsHTTPError(code, "remote ref fetch failed")
	}
	var ref struct {
		SnapID string `json:"snap_id"`
	}
	if err = json.Unmarshal(data, &ref); err != nil || ref.SnapID == "" {
		return vcsSnapshot{}, 0, 0, fmt.Errorf("invalid remote ref response")
	}
	tipSnap, snaps, blobs, err := fetchHistory(root, projectID, h, ref.SnapID, sparse)
	if err != nil {
		return tipSnap, snaps, blobs, err
	}
	localTip := vcsBranchTip(root, branch)
	if localTip != "" && localTip != ref.SnapID && !force && !vcsIsAncestor(root, localTip, ref.SnapID) {
		return tipSnap, snaps, blobs, fail(4, "non-fast-forward pull on %s (local=%s remote=%s); pass --force", branch, localTip, ref.SnapID)
	}
	return tipSnap, snaps, blobs, nil
}
func fetchHistory(root, projectID string, h endpoint, tipID string, sparse []string) (vcsSnapshot, int, int, error) {
	var err error
	seen := map[string]bool{}
	queue := []string{tipID}
	snaps, blobs := 0, 0
	var tipSnap vcsSnapshot
	var totalBytes int64
	const vcsMaxTransferBytes = int64(2 << 30) // 2 GiB cumulative pull cap
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == "" || seen[cur] {
			continue
		}
		seen[cur] = true
		if !filepath.IsLocal(cur) || filepath.Base(cur) != cur || cur == "." {
			return tipSnap, snaps, blobs, fail(7, "invalid remote snapshot ID")
		}
		dstSnap := filepath.Join(vcsDir(root), "snapshots", cur+".json")
		var snap vcsSnapshot
		// A cached manifest may come from a narrower sparse checkout. Walk
		// every selected object even when no manifest needs downloading.
		sraw, readErr := os.ReadFile(dstSnap)
		cached := readErr == nil && json.Unmarshal(sraw, &snap) == nil && snap.ID == cur
		if !cached {
			sc, raw, e := h.vcsDo("GET", h.vcsURL(projectID, "snapshots/"+cur), "", nil)
			if e != nil {
				return tipSnap, snaps, blobs, e
			}
			if sc != 200 {
				return tipSnap, snaps, blobs, vcsHTTPError(sc, fmt.Sprintf("snapshot fetch %s failed", cur))
			}
			sraw = raw
			snap = vcsSnapshot{}
			if json.Unmarshal(sraw, &snap) != nil || snap.ID != cur {
				return tipSnap, snaps, blobs, fail(7, "invalid remote snapshot %s", cur)
			}
		}
		if cur == tipID {
			tipSnap = snap
		}
		for rel, hash := range snap.Tree {
			if _, e := hex.DecodeString(hash); len(hash) != 64 || e != nil {
				return tipSnap, snaps, blobs, fail(7, "invalid blob ID in snapshot %s", cur)
			}
			if !vcsMatchesSparse(rel, sparse) {
				continue
			}
			dstBlob := filepath.Join(vcsDir(root), "objects", hash[:2], hash[2:])
			if vcsBlobExists(root, hash) {
				continue
			}
			bc, braw, err := h.vcsDo("GET", h.vcsURL(projectID, "blobs/"+hash), "", nil)
			if err != nil {
				return tipSnap, snaps, blobs, err
			}
			if bc != 200 {
				return tipSnap, snaps, blobs, vcsHTTPError(bc, fmt.Sprintf("blob fetch %s failed", hash[:12]))
			}
			if err = vcsVerifyBlobDigest(braw, hash); err != nil {
				return tipSnap, snaps, blobs, err
			}
			totalBytes += int64(len(braw))
			if totalBytes > vcsMaxTransferBytes {
				return tipSnap, snaps, blobs, fail(7, "remote pull exceeds %d MiB transfer limit", vcsMaxTransferBytes/(1<<20))
			}
			if err = vcsWriteAtomic(dstBlob, braw, 0600); err != nil {
				return tipSnap, snaps, blobs, err
			}
			blobs++
		}
		if !cached {
			if err = vcsWriteAtomic(dstSnap, sraw, 0600); err != nil {
				return tipSnap, snaps, blobs, err
			}
			snaps++
		}
		queue = append(queue, snap.allParents()...)
	}
	return tipSnap, snaps, blobs, nil
}

// vcsDiffHTTP queries siltpmd for a server-side tree diff without downloading blobs.
func vcsDiffHTTP(projectID, fromID, toID, prefix string, h endpoint) (vcsDiffResult, error) {
	q := url.Values{}
	q.Set("from", fromID)
	q.Set("to", toID)
	if prefix != "" {
		q.Set("prefix", prefix)
	}
	sc, body, err := h.vcsDo("GET", h.vcsURL(projectID, "diff?"+q.Encode()), "", nil)
	if err != nil {
		return vcsDiffResult{}, err
	}
	if sc == 404 {
		return vcsDiffResult{}, fail(3, "snapshot not found on remote")
	}
	if sc != 200 {
		return vcsDiffResult{}, fail(5, "remote diff failed (%d)", sc)
	}
	var res vcsDiffResult
	if err = json.Unmarshal(body, &res); err != nil {
		return vcsDiffResult{}, err
	}
	return res, nil
}
