package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/spf13/cobra"
)

// cmdKeygen generates the shared Ed25519 bundle signing key for multi-pod deployments: a
// base64 32-byte seed (SF_BUNDLE_SIGNING_KEY) and its base64 public key
// (SF_BUNDLE_PUBLIC_KEY), the format sf-engine signs with. It needs no server or data dir.
func cmdKeygen(_ *app) *cobra.Command {
	var out string
	c := &cobra.Command{Use: "keygen", Short: "Generate a bundle signing key pair (SF_BUNDLE_SIGNING_KEY, SF_BUNDLE_PUBLIC_KEY) as an env file",
		Long: "Writes SF_BUNDLE_SIGNING_KEY and SF_BUNDLE_PUBLIC_KEY in env-file format, for example\n" +
			"  stateforensics keygen --out bundle-signing.env\n" +
			"  kubectl create secret generic sf-bundle-signing --from-env-file=bundle-signing.env\n" +
			"With --out the file is created with mode 0600 (never overwritten) and only the public key is printed.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			pub, priv, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				return err
			}
			pk := base64.StdEncoding.EncodeToString(pub)
			env := fmt.Sprintf("SF_BUNDLE_SIGNING_KEY=%s\nSF_BUNDLE_PUBLIC_KEY=%s\n", base64.StdEncoding.EncodeToString(priv.Seed()), pk)
			if out == "" {
				_, err := fmt.Fprint(cmd.OutOrStdout(), env)
				return err
			}
			f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if errors.Is(err, fs.ErrExist) {
				return &exitError{code: 2, msg: "error: " + out + " exists; refusing to replace a signing key (bundles signed with it would no longer verify as trusted)"}
			}
			if err != nil {
				return err
			}
			if _, err := f.WriteString(env); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "wrote %s\nSF_BUNDLE_PUBLIC_KEY=%s\n", out, pk)
			return err
		}}
	c.Flags().StringVar(&out, "out", "", "write the env file here (mode 0600) instead of stdout")
	return c
}
