package siltpm

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type ed25519SigFile struct {
	Scheme      string `json:"scheme"`
	Snapshot    string `json:"snapshot"`
	TreeHash    string `json:"tree_hash"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
	Signature   string `json:"signature"`
	SignedAt    string `json:"signed_at"`
}

func ed25519CanonicalPayload(snap vcsSnapshot) []byte {
	return []byte("siltpm-ed25519-v1\n" + snap.ID + "\n" + snap.TreeHash + "\n")
}

func ed25519Fingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

func ed25519KeysDir() (string, error) {
	home, err := homeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "keys"), nil
}

func readEd25519PrivateKey(path string) (ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fail(2, "invalid Ed25519 private key file %q (expected 32-byte hex seed)", path)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func parseEd25519PublicKeyArg(val string) (ed25519.PublicKey, error) {
	val = strings.TrimSpace(val)
	if info, err := os.Stat(val); err == nil && info.Mode().IsRegular() {
		raw, err := os.ReadFile(val)
		if err != nil {
			return nil, err
		}
		val = strings.TrimSpace(string(raw))
	}
	b, err := hex.DecodeString(val)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, fail(2, "invalid Ed25519 public key (expected 32-byte hex or key file path)")
	}
	return ed25519.PublicKey(b), nil
}

func (a *App) vcsEd25519KeygenCommand(grp *cobra.Command) {
	kg := &cobra.Command{
		Use:   "keygen",
		Short: "Generate a built-in Ed25519 signing keypair (no GPG or SSH required)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			name, _ := c.Flags().GetString("name")
			outDir, _ := c.Flags().GetString("out-dir")
			force, _ := c.Flags().GetBool("force")
			if name == "" {
				name = "default"
			}
			if strings.ContainsAny(name, `/\.:`) || strings.HasPrefix(name, "-") {
				return fail(2, "invalid key name %q", name)
			}
			if outDir == "" {
				var err error
				outDir, err = ed25519KeysDir()
				if err != nil {
					return err
				}
			}
			if err := os.MkdirAll(outDir, 0700); err != nil {
				return err
			}
			privPath := filepath.Join(outDir, name+".ed25519")
			pubPath := filepath.Join(outDir, name+".ed25519.pub")
			if !force {
				if _, err := os.Lstat(privPath); !os.IsNotExist(err) {
					return fail(4, "key %q already exists; pass --force to replace", privPath)
				}
			}
			pub, priv, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				return err
			}
			if err := vcsWriteAtomic(privPath, []byte(hex.EncodeToString(priv.Seed())+"\n"), 0600); err != nil {
				return err
			}
			pubHex := hex.EncodeToString(pub)
			if err := vcsWriteAtomic(pubPath, []byte(pubHex+"\n"), 0644); err != nil {
				return err
			}
			fp := ed25519Fingerprint(pub)
			return a.out(map[string]any{
				"scheme":      "ed25519",
				"name":        name,
				"private_key": privPath,
				"public_key":  pubPath,
				"pub_hex":     pubHex,
				"fingerprint": fp,
			}, "Generated Ed25519 key %s (fingerprint %s)\nPrivate: %s\nPublic:  %s", name, fp, privPath, pubPath)
		},
	}
	kg.Flags().String("name", "default", "Keypair name")
	kg.Flags().String("out-dir", "", "Output directory (default: SILTPM_HOME/keys)")
	kg.Flags().Bool("force", false, "Overwrite an existing keypair")
	grp.AddCommand(kg)
}

func signSnapshotEd25519(root string, snap vcsSnapshot, keyPath string) (map[string]any, error) {
	if keyPath == "" {
		dir, err := ed25519KeysDir()
		if err != nil {
			return nil, err
		}
		keyPath = filepath.Join(dir, "default.ed25519")
	}
	if _, err := os.Stat(keyPath); os.IsNotExist(err) {
		return nil, fail(3, "no Ed25519 key found at %s (run `siltpm snap keygen`, or pass --key, --ssh, or --gpg)", keyPath)
	}
	priv, err := readEd25519PrivateKey(keyPath)
	if err != nil {
		return nil, err
	}
	pub := priv.Public().(ed25519.PublicKey)
	sig := ed25519.Sign(priv, ed25519CanonicalPayload(snap))
	rec := ed25519SigFile{
		Scheme:      "ed25519",
		Snapshot:    snap.ID,
		TreeHash:    snap.TreeHash,
		PublicKey:   hex.EncodeToString(pub),
		Fingerprint: ed25519Fingerprint(pub),
		Signature:   hex.EncodeToString(sig),
		SignedAt:    time.Now().UTC().Format(time.RFC3339),
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return nil, err
	}
	sigDir := filepath.Join(vcsDir(root), "sigs")
	if err := os.MkdirAll(sigDir, 0700); err != nil {
		return nil, err
	}
	dst := filepath.Join(sigDir, snap.ID+".ed25519.sig")
	if err := vcsWriteAtomic(dst, raw, 0600); err != nil {
		return nil, err
	}
	return map[string]any{
		"snapshot":    snap.ID,
		"scheme":      "ed25519",
		"fingerprint": rec.Fingerprint,
		"sig":         dst,
	}, nil
}

func verifySnapshotEd25519(sigPath string, snap vcsSnapshot, expectedPub string) (map[string]any, error) {
	raw, err := os.ReadFile(sigPath)
	if err != nil {
		return nil, err
	}
	var rec ed25519SigFile
	if err := json.Unmarshal(raw, &rec); err != nil || rec.Scheme != "ed25519" {
		return nil, fail(7, "corrupt Ed25519 signature file %s", sigPath)
	}
	if rec.Snapshot != snap.ID || rec.TreeHash != snap.TreeHash {
		return nil, fail(7, "Ed25519 signature metadata mismatch for %s", shortSnapID(snap.ID))
	}
	pubBytes, err := hex.DecodeString(rec.PublicKey)
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		return nil, fail(7, "invalid public key inside %s", sigPath)
	}
	sigBytes, err := hex.DecodeString(rec.Signature)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return nil, fail(7, "invalid signature bytes inside %s", sigPath)
	}
	pub := ed25519.PublicKey(pubBytes)
	trustedChecked := false
	if expectedPub != "" {
		want, err := parseEd25519PublicKeyArg(expectedPub)
		if err != nil {
			return nil, err
		}
		if !want.Equal(pub) {
			return nil, fail(7, "Ed25519 signature key mismatch for %s (got fingerprint %s)", shortSnapID(snap.ID), ed25519Fingerprint(pub))
		}
		trustedChecked = true
	}
	if !ed25519.Verify(pub, ed25519CanonicalPayload(snap), sigBytes) {
		return nil, fail(7, "Ed25519 signature verification failed for %s", shortSnapID(snap.ID))
	}
	return map[string]any{
		"snapshot":            snap.ID,
		"scheme":              "ed25519",
		"valid":               true,
		"fingerprint":         ed25519Fingerprint(pub),
		"public_key":          rec.PublicKey,
		"trusted_key_checked": trustedChecked,
	}, nil
}
