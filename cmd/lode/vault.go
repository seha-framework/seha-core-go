package main

import (
	"errors"
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"io"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/vault"
)

// vaultKey finds the key; in the local environment a missing key is created
// in var/vault.key when create is true and no sealed file exists yet.
func vaultKey(root string, create bool, errw io.Writer) (vault.Key, vault.Source, error) {
	local := envOrLocal() == config.EnvLocal
	k, src, err := vault.FindKey(root, local)
	if !errors.Is(err, vault.ErrNoKey) || !create || !local || vault.Exists(root) {
		return k, src, err
	}
	if k, err = vault.NewKey(); err != nil {
		return k, 0, err
	}
	if err := vault.WriteKeyFile(root, k); err != nil {
		return k, 0, err
	}
	i18n.Fprintf(errw, "lode: vault key created in %s (never commit it; in production, provide it through %s)\n", vault.LocalKeyFile, vault.KeyEnv)
	return k, vault.FromFile, nil
}

func cmdVaultSeal(root string, args []string, out, errw io.Writer) int {
	var name string
	remove := false
	for _, a := range args {
		switch {
		case a == "--remove":
			remove = true
		case name == "" && vault.ValidName(a):
			name = a
		default:
			fmt.Fprintln(errw, i18n.T("usage: lode vault:seal NAME [--remove]   (NAME: A-Z, 0-9, _)"))
			return 2
		}
	}
	if name == "" {
		fmt.Fprintln(errw, i18n.T("usage: lode vault:seal NAME [--remove]   (NAME: A-Z, 0-9, _)"))
		return 2
	}
	k, _, err := vaultKey(root, !remove, errw)
	if err != nil {
		i18n.Fprintf(errw, "lode vault:seal: %v\n", err)
		return 1
	}
	m, err := vault.Open(root, k)
	if errors.Is(err, vault.ErrNoVault) {
		m, err = map[string]string{}, nil
	}
	if err != nil {
		i18n.Fprintf(errw, "lode vault:seal: %v\n", err)
		return 1
	}
	if remove {
		if _, ok := m[name]; !ok {
			i18n.Fprintf(errw, "lode vault:seal: %s is not in the vault\n", name)
			return 1
		}
		delete(m, name)
	} else {
		v, err := readSecret(i18n.Sprintf("value of %s: ", name), errw)
		if err != nil {
			i18n.Fprintf(errw, "lode vault:seal: %v\n", err)
			return 1
		}
		if v == "" {
			fmt.Fprintln(errw, i18n.T("lode vault:seal: empty value refused"))
			return 1
		}
		m[name] = v
	}
	if err := vault.Seal(root, k, m); err != nil {
		i18n.Fprintf(errw, "lode vault:seal: %v\n", err)
		return 1
	}
	verb := i18n.T("sealed")
	if remove {
		verb = i18n.T("removed")
	}
	i18n.Fprintf(out, "%s %s (%d secrets in %s)\n", name, i18n.T(verb), len(m), vault.File)
	return 0
}

func cmdVaultOpen(root string, args []string, out, errw io.Writer) int {
	if len(args) > 1 || (len(args) == 1 && !vault.ValidName(args[0])) {
		fmt.Fprintln(errw, i18n.T("usage: lode vault:open [NAME]"))
		return 2
	}
	k, _, err := vaultKey(root, false, errw)
	if err != nil {
		i18n.Fprintf(errw, "lode vault:open: %v\n", err)
		return 1
	}
	m, err := vault.Open(root, k)
	if err != nil {
		i18n.Fprintf(errw, "lode vault:open: %v\n", err)
		return 1
	}
	if len(args) == 1 {
		v, ok := m[args[0]]
		if !ok {
			i18n.Fprintf(errw, "lode vault:open: %s is not in the vault\n", args[0])
			return 1
		}
		fmt.Fprintln(out, v)
		return 0
	}
	for _, n := range vault.Names(m) {
		fmt.Fprintln(out, n)
	}
	return 0
}

func cmdVaultRotate(root string, args []string, out, errw io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(errw, i18n.T("usage: lode vault:rotate"))
		return 2
	}
	k, src, err := vaultKey(root, false, errw)
	if err != nil {
		i18n.Fprintf(errw, "lode vault:rotate: %v\n", err)
		return 1
	}
	m, err := vault.Open(root, k)
	if err != nil {
		i18n.Fprintf(errw, "lode vault:rotate: %v\n", err)
		return 1
	}
	nk, err := vault.NewKey()
	if err != nil {
		i18n.Fprintf(errw, "lode vault:rotate: %v\n", err)
		return 1
	}
	if src == vault.FromFile {
		// If the new key cannot be written after sealing, print it so the
		// vault stays recoverable.
		if err := vault.Seal(root, nk, m); err != nil {
			i18n.Fprintf(errw, "lode vault:rotate: %v\n", err)
			return 1
		}
		if err := vault.WriteKeyFile(root, nk); err != nil {
			i18n.Fprintf(errw, "lode vault:rotate: vault re-encrypted but key not written (%v)\nnew key: %s\n", err, nk.Encode())
			return 1
		}
		i18n.Fprintf(out, "vault re-encrypted (%d secrets), new key in %s\n", len(m), vault.LocalKeyFile)
		return 0
	}
	if err := vault.Seal(root, nk, m); err != nil {
		i18n.Fprintf(errw, "lode vault:rotate: %v\n", err)
		return 1
	}
	i18n.Fprintf(out, "vault re-encrypted (%d secrets). Replace %s with the new key:\n%s\n", len(m), vault.KeyEnv, nk.Encode())
	return 0
}
