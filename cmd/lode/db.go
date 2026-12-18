package main

import (
	"io"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/i18n"
)

// cmdDBCreate creates the configured database, outside production only.
func cmdDBCreate(root string, out, errw io.Writer) int {
	env := envOrLocal()
	if env == config.EnvProd {
		i18n.Fprintf(errw, "lode: db:create is refused in production\n")
		return 1
	}
	cfg, err := config.Load(root, env)
	if err != nil {
		i18n.Fprintf(errw, "lode: %v\n", err)
		return 1
	}
	created, err := data.CreateDatabase(cfg.Database)
	if err != nil {
		i18n.Fprintf(errw, "lode: %v\n", err)
		return 1
	}
	if created {
		i18n.Fprintf(out, "database created\n")
	} else {
		i18n.Fprintf(out, "database already present\n")
	}
	return 0
}
