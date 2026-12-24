package cli

import (
	"encoding/base64"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/rolloutlab/rolloutlab/internal/boot"
	"github.com/rolloutlab/rolloutlab/internal/bundle"
)

// keysCmd lists and rotates the bundle signing key ring of the local data dir (RL-FR-27, §17.3
// rotate secrets). Private keys are never printed.
func keysCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "keys list|rotate",
		Short: "List the bundle signing key ring, or rotate the signing key (the old key keeps verifying its bundles)",
		Long: "keys list   shows the active signing key and the retired keys that still verify bundles.\n" +
			"keys rotate retires the active key (its public key is added to signing.retired) and creates a new\n" +
			"            key that signs from now on. Restart serve and worker processes so they sign with it.\n" +
			"With ROLLOUTLAB_SIGNING_KEY_FILE the key belongs to the secret manager: rotate it there (docs/guides/secrets.md).",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := boot.Config{DataDir: g.dataDir}
			cfg.FromEnv()
			retiredPath := cfg.RetiredKeysFile
			if retiredPath == "" {
				retiredPath = filepath.Join(cfg.DataDir, bundle.RetiredKeysName)
			}
			keyPath := filepath.Join(cfg.DataDir, "signing.key")
			switch args[0] {
			case "list":
				var s *bundle.Signer
				var err error
				if cfg.SigningKeyFile != "" {
					s, err = bundle.LoadMountedKeyRing(cfg.SigningKeyFile, retiredPath)
				} else {
					s, err = bundle.LoadKeyRing(keyPath, retiredPath)
				}
				if err != nil {
					return err
				}
				retired, err := bundle.LoadRetiredKeys(retiredPath)
				if err != nil {
					return err
				}
				type key struct {
					KeyID     string `json:"keyId"`
					PublicKey string `json:"publicKey"`
					Status    string `json:"status"`
					RetiredAt string `json:"retiredAt,omitempty"`
				}
				keys := []key{{KeyID: bundle.KeyID(s.Pub), PublicKey: base64.StdEncoding.EncodeToString(s.Pub), Status: "active"}}
				for _, r := range retired {
					keys = append(keys, key{KeyID: r.KeyID, PublicKey: base64.StdEncoding.EncodeToString(r.PublicKey), Status: "retired", RetiredAt: r.RetiredAt.Format(time.RFC3339)})
				}
				g.emit(map[string]any{"keys": keys, "retiredFile": retiredPath}, func(w io.Writer) {
					for _, k := range keys {
						fmt.Fprintf(w, "%-8s %s %s\n", k.Status, k.KeyID, k.RetiredAt)
					}
				})
				return nil
			case "rotate":
				if cfg.SigningKeyFile != "" {
					return exitf(ExitPolicy, "the signing key is mounted from a secret manager (ROLLOUTLAB_SIGNING_KEY_FILE=%s): rotate it there and add the old public key to %s (docs/guides/secrets.md)", cfg.SigningKeyFile, retiredPath)
				}
				old, next, err := bundle.RotateSigningKey(keyPath, retiredPath)
				if err != nil {
					return err
				}
				out := map[string]any{"retired": bundle.KeyID(old.Pub), "active": bundle.KeyID(next.Pub), "retiredFile": retiredPath,
					"note": "restart serve and worker processes to sign with the new key; the retired key keeps verifying the bundles it signed"}
				g.emit(out, func(w io.Writer) {
					fmt.Fprintf(w, "retired %s\nactive  %s\n%s\n", out["retired"], out["active"], out["note"])
				})
				return nil
			}
			return exitf(ExitPolicy, "usage: rolloutlab keys list|rotate")
		},
	}
}
