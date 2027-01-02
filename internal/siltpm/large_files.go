package siltpm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/piyushgargog/silt/internal/asset"
	"github.com/spf13/cobra"
)

type assetRemote struct {
	path, token string
	web         bool
}

func resolveAssetRemote(c *cobra.Command) (assetRemote, error) {
	var dst assetRemote
	raw, _ := c.Flags().GetString("remote")
	key, _ := c.Flags().GetString("token-env")
	if strings.TrimSpace(raw) == "" {
		return dst, fail(2, "--remote DIR or HTTPS URL required")
	}
	dst.path = raw
	if !strings.Contains(raw, "://") {
		if key != "" {
			return dst, fail(2, "--token-env requires an HTTPS remote")
		}
		return dst, nil
	}
	u, e := url.Parse(raw)
	if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return dst, fail(2, "expected an HTTPS base URL without credentials, query or fragment")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback()) {
		return dst, fail(2, "use HTTPS for remote assets")
	}
	if key != "" {
		dst.token = os.Getenv(key)
		if dst.token == "" {
			return dst, fail(5, "missing token environment variable")
		}
	}
	dst.web = true
	dst.path = strings.TrimRight(raw, "/")
	return dst, nil
}

func (dst assetRemote) request(ctx context.Context, hash string, src *os.File) (io.ReadCloser, error) {
	method := http.MethodGet
	var body io.Reader
	if src != nil {
		method = http.MethodPut
		body = src
	}
	req, e := http.NewRequestWithContext(ctx, method, dst.path+"/"+hash, body)
	if e != nil {
		return nil, e
	}
	if src != nil {
		info, e := src.Stat()
		if e != nil {
			return nil, e
		}
		req.ContentLength = info.Size()
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	if dst.token != "" {
		req.Header.Set("Authorization", "Bearer "+dst.token)
	}
	client := http.Client{Timeout: 15 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return nil, fail(6, "asset request failed: %v", e)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		res.Body.Close()
		code := 6
		switch res.StatusCode {
		case 401, 403:
			code = 5
		case 404:
			code = 3
		case 413, 422:
			code = 7
		}
		return nil, fail(code, "asset store returned HTTP %d", res.StatusCode)
	}
	return res.Body, nil
}

func (dst assetRemote) push(ctx context.Context, dir, hash string) error {
	f, e := os.Open(filepath.Join(dir, hash))
	if e != nil {
		return e
	}
	defer f.Close()
	if !dst.web {
		_, _, e = asset.Store(dst.path, hash, f)
		if e != nil {
			return fail(6, "write asset store: %v", e)
		}
		return nil
	}
	body, e := dst.request(ctx, hash, f)
	if e != nil {
		return e
	}
	return body.Close()
}

func (dst assetRemote) pull(ctx context.Context, dir, hash, out string) (int64, error) {
	if !asset.Valid(hash) {
		return 0, fail(2, "expected a SHA-256 object name")
	}
	var body io.ReadCloser
	var e error
	if dst.web {
		body, e = dst.request(ctx, hash, nil)
	} else {
		body, e = os.Open(filepath.Join(dst.path, hash))
		if os.IsNotExist(e) {
			return 0, fail(3, "asset not found")
		}
	}
	if e != nil {
		return 0, e
	}
	defer body.Close()
	_, size, e := asset.Store(dir, hash, body)
	if errors.Is(e, asset.ErrInvalid) {
		return 0, fail(7, "%v", e)
	}
	if e != nil || out == "" {
		return size, e
	}
	f, e := os.Open(filepath.Join(dir, hash))
	if e != nil {
		return 0, e
	}
	defer f.Close()
	target, e := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(e) {
		return 0, fail(4, "choose a new output file")
	}
	if e != nil {
		return 0, e
	}
	_, e = io.Copy(target, f)
	if err := target.Close(); e == nil {
		e = err
	}
	if e != nil {
		_ = os.Remove(out)
	}
	return size, e
}

func scanAssets(ctx context.Context, root string, pats []string, dst *assetRemote, includeIgnored bool) ([]map[string]any, int, error) {
	rows := []map[string]any{}
	sent := map[string]bool{}
	ig := loadVCSIgnore(root)
	cache := filepath.Join(vcsDir(root), "lfs")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		rel, e := filepath.Rel(root, path)
		if e != nil || rel == "." {
			return e
		}
		rel = filepath.ToSlash(rel)
		if vcsShouldSkip(rel) || !includeIgnored && ig.match(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if strings.EqualFold(d.Name(), ".siltpm") || strings.EqualFold(d.Name(), ".git") || strings.EqualFold(d.Name(), ".silt") {
				return filepath.SkipDir
			}
			if _, e := os.Lstat(filepath.Join(path, ".git")); !os.IsNotExist(e) {
				return filepath.SkipDir
			}
			if dst != nil && !dst.web && samePath(path, dst.path) {
				return filepath.SkipDir
			}
			ig.loadDir(root, rel)
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		for _, pat := range pats {
			ok, e := filepath.Match(pat, d.Name())
			if e != nil {
				return e
			}
			if !ok {
				continue
			}
			f, e := os.Open(path)
			if e != nil {
				return e
			}
			defer f.Close()
			var hash string
			var size int64
			if dst != nil {
				hash, size, e = asset.Store(cache, "", f)
				if errors.Is(e, asset.ErrInvalid) {
					return fail(7, "%v", e)
				}
				if e != nil {
					return e
				}
				if !sent[hash] {
					if e = dst.push(ctx, cache, hash); e != nil {
						return e
					}
					sent[hash] = true
				}
			} else {
				h := sha256.New()
				size, e = io.Copy(h, f)
				if e != nil {
					return e
				}
				hash = hex.EncodeToString(h.Sum(nil))
			}
			rows = append(rows, map[string]any{"path": rel, "size": size, "sha256": hash})
			break
		}
		return nil
	})
	return rows, len(sent), err
}
