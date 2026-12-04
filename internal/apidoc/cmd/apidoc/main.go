// Command apidoc writes docs/openapi.json, the document SkyNotify serves:
// docs/swagger.json (swag) merged with docs/*-public.openapi.yaml. Run from
// the repository root after swag init (`make docs`).
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/skylab-kulubu/skynotify-backend/internal/apidoc"
)

func main() {
	if err := run("docs"); err != nil {
		fmt.Fprintln(os.Stderr, "apidoc:", err)
		os.Exit(1)
	}
}

func run(dir string) error {
	document, err := apidoc.BuildDir(dir)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "openapi.json"), document, 0o644)
}
