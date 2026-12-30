package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/zalando/go-keyring"
)

const service = "omega"

func tokenEnv(name string) string {
	return "OMEGA_TOKEN_" + strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(name))
}

// Token returns an account's token from OMEGA_TOKEN_<NAME> or the keychain.
func Token(a Account) (string, error) {
	if t := os.Getenv(tokenEnv(a.Name)); t != "" {
		return t, nil
	}
	t, err := keyring.Get(service, a.Type+"/"+a.Name)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", fmt.Errorf("no token saved; run: omega auth add %s %s", a.Type, a.Name)
	}
	return t, err
}

func SetToken(a Account, token string) error {
	return keyring.Set(service, a.Type+"/"+a.Name, token)
}

func DeleteToken(a Account) error {
	err := keyring.Delete(service, a.Type+"/"+a.Name)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}
