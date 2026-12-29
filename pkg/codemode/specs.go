package codemode

import (
	"embed"
	"fmt"
	"strings"
)

//go:embed specs/*.json
var bundledSpecsFS embed.FS

const BundledSpecPrefix = "bundled:"

var bundledSpecFiles = map[string]string{
	"meta":      "specs/meta.json",
	"smartlead": "specs/smartlead.json",
}

func BundledSpec(name string) ([]byte, error) {
	file, ok := bundledSpecFiles[strings.TrimSpace(name)]
	if !ok {
		return nil, fmt.Errorf("no bundled spec named %s", name)
	}
	return bundledSpecsFS.ReadFile(file)
}
