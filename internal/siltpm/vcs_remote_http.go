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
	data, err := io.ReadAll(io.LimitReader(res.Body, VCSMaxBundleBytes+1))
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

func readLocalBlobWire(root, hash string) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(vcsDir(root), "objects", hash[:2], hash[2:]))
	if err != nil {
		if os.IsNotExist(err) {
			plain, perr := vcsReadBlob(root, hash)
			if perr != nil {
				return nil, fmt.Errorf("missing local blob %s: %w", hash, err)
			}
			return gzipBytes(plain)
		}
		return nil, err
	}
	return raw, nil
}

func uploadBlobsBatch(root, projectID string, h endpoint, hashes []string) (int, bool, error) {
	if len(hashes) < 4 {
		return 0, false, nil
	}
	// Ask server which hashes are actually missing in chunks of VCSMaxBatchHashes.
	var missing []string
	for start := 0; start < len(hashes); start += VCSMaxBatchHashes {
		end := min(len(hashes), start+VCSMaxBatchHashes)
		body, _ := json.Marshal(map[string][]string{"hashes": hashes[start:end]})
		sc, resp, err := h.vcsDo("POST", h.vcsURL(projectID, "blobs/missing"), "application/json", body)
		if err != nil {
			return 0, true, err
		}
		if sc == http.StatusNotFound || sc == http.StatusMethodNotAllowed {
			return 0, false, nil // Older siltpmd: fall back to per-object HEAD/PUT.
		}
		if sc != 200 {
			return 0, true, vcsHTTPError(sc, "batch blob probe failed")
		}
		var mr struct {
			Missing []string `json:"missing"`
		}
		if err := json.Unmarshal(resp, &mr); err != nil {
			return 0, true, fail(7, "invalid batch probe response")
		}
		missing = append(missing, mr.Missing...)
	}
	if len(missing) == 0 {
		return 0, true, nil
	}
	// Stream missing blobs in SLBLDL01 chunks up to 32 MiB each.
	const chunkTarget = 32 << 20
	var batch []VCSBundleEntry
	batchBytes := 8
	uploaded := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		wire, err := EncodeVCSBlobBundle(batch)
		if err != nil {
			return err
		}
		sc, _, err := h.vcsDo("POST", h.vcsURL(projectID, "blobs/bundle"), VCSBlobBundleMIME, wire)
		if err != nil {
			return err
		}
		if sc != 200 {
			return vcsHTTPError(sc, "batch blob upload failed")
		}
		uploaded += len(batch)
		batch = nil
		batchBytes = 8
		return nil
	}
	for _, hash := range missing {
		raw, err := readLocalBlobWire(root, hash)
		if err != nil {
			return uploaded, true, err
		}
		if len(raw) > VCSMaxSingleBlobWire {
			return uploaded, true, fail(2, "blob %s exceeds %d MiB wire limit", hash[:12], VCSMaxSingleBlobWire>>20)
		}
		if batchBytes+68+len(raw) > chunkTarget || len(batch) >= VCSMaxBatchHashes {
			if err := flush(); err != nil {
				return uploaded, true, err
			}
		}
		batch = append(batch, VCSBundleEntry{Hash: hash, Body: raw})
		batchBytes += 68 + len(raw)
	}
	if err := flush(); err != nil {
		return uploaded, true, err
	}
	return uploaded, true, nil
}

func fetchBlobsBatch(root, projectID string, h endpoint, hashes []string, totalBytes *int64, capBytes int64) (int, bool, error) {
	if len(hashes) < 4 {
		return 0, false, nil
	}
	fetched := 0
	for start := 0; start < len(hashes); start += 200 {
		end := min(len(hashes), start+200)
		body, _ := json.Marshal(map[string][]string{"hashes": hashes[start:end]})
		sc, resp, err := h.vcsDo("POST", h.vcsURL(projectID, "blobs/fetch"), "application/json", body)
		if err != nil {
			return fetched, true, err
		}
		if sc == http.StatusNotFound || sc == http.StatusMethodNotAllowed {
			return fetched, false, nil // Older siltpmd: fall back to per-object GET.
		}
		if sc != 200 {
			return fetched, true, vcsHTTPError(sc, "batch blob fetch failed")
		}
		entries, err := DecodeVCSBlobBundle(bytes.NewReader(resp), VCSMaxBundleBytes)
		if err != nil {
			return fetched, true, fail(7, "invalid batch blob bundle: %v", err)
		}
		for _, e := range entries {
			if err := vcsVerifyBlobDigest(e.Body, e.Hash); err != nil {
				return fetched, true, err
			}
			*totalBytes += int64(len(e.Body))
			if *totalBytes > capBytes {
				return fetched, true, fail(7, "remote pull exceeds %d MiB transfer limit", capBytes/(1<<20))
			}
			dstBlob := filepath.Join(vcsDir(root), "objects", e.Hash[:2], e.Hash[2:])
			if err := vcsWriteAtomic(dstBlob, e.Body, 0600); err != nil {
				return fetched, true, err
			}
			fetched++
		}
	}
	return fetched, true, nil
}

func uploadHistory(root, projectID string, h endpoint, tipID, remoteTip string) (vcsSnapshot, int, int, error) {
	seen := map[string]bool{}
	queue := []string{tipID}
	snaps, blobs := 0, 0
	var tipSnap vcsSnapshot
	var pendingSnaps []vcsSnapshot
	seenBlob := map[string]bool{}
	var allHashes []string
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
		for _, hash := range snap.Tree {
			if _, e := hex.DecodeString(hash); len(hash) != 64 || e != nil {
				return tipSnap, snaps, blobs, fail(7, "invalid blob ID")
			}
			if !seenBlob[hash] {
				seenBlob[hash] = true
				allHashes = append(allHashes, hash)
			}
		}
		pendingSnaps = append(pendingSnaps, snap)
		queue = append(queue, snap.allParents()...)
	}

	// Prefer batched SLBLDL01 wire upload when pushing >= 4 unique blobs.
	batchN, handled, berr := uploadBlobsBatch(root, projectID, h, allHashes)
	if berr != nil {
		return tipSnap, snaps, blobs, berr
	}
	if handled {
		blobs += batchN
	} else {
		for _, hash := range allHashes {
			if hc, _, herr := h.vcsDo("HEAD", h.vcsURL(projectID, "blobs/"+hash), "", nil); herr == nil && hc == 200 {
				continue
			}
			raw, err := readLocalBlobWire(root, hash)
			if err != nil {
				return vcsSnapshot{}, snaps, blobs, err
			}
			sc, _, err := h.vcsDo("PUT", h.vcsURL(projectID, "blobs/"+hash), "application/octet-stream", raw)
			if err != nil {
				return vcsSnapshot{}, snaps, blobs, err
			}
			if sc != 204 {
				return vcsSnapshot{}, snaps, blobs, vcsHTTPError(sc, "blob upload failed")
			}
			blobs++
		}
	}
	for _, snap := range pendingSnaps {
		snapRaw, _ := json.Marshal(snap)
		sc, _, err := h.vcsDo("PUT", h.vcsURL(projectID, "snapshots/"+snap.ID), "application/json", snapRaw)
		if err != nil {
			return vcsSnapshot{}, snaps, blobs, err
		}
		if sc != 204 {
			return vcsSnapshot{}, snaps, blobs, vcsHTTPError(sc, "snapshot upload failed")
		}
		snaps++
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
		seenMissing := map[string]bool{}
		var missingHashes []string
		for rel, hash := range snap.Tree {
			if _, e := hex.DecodeString(hash); len(hash) != 64 || e != nil {
				return tipSnap, snaps, blobs, fail(7, "invalid blob ID in snapshot %s", cur)
			}
			if !vcsMatchesSparse(rel, sparse) {
				continue
			}
			if vcsBlobExists(root, hash) || seenMissing[hash] {
				continue
			}
			seenMissing[hash] = true
			missingHashes = append(missingHashes, hash)
		}
		batchN, handled, berr := fetchBlobsBatch(root, projectID, h, missingHashes, &totalBytes, vcsMaxTransferBytes)
		if berr != nil {
			return tipSnap, snaps, blobs, berr
		}
		if handled {
			blobs += batchN
		} else {
			for _, hash := range missingHashes {
				dstBlob := filepath.Join(vcsDir(root), "objects", hash[:2], hash[2:])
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
