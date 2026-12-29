package api

import (
	"os"
	"testing"

	"github.com/simonbalfe/flockr/pkg/codemode"
)

func TestMain(m *testing.M) {
	code := m.Run()
	codemode.Shutdown()
	os.Exit(code)
}
