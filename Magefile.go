//go:build mage
// +build mage

package main

import (
	"os"
	"os/exec"

	// mage:import
	build "github.com/grafana/grafana-plugin-sdk-go/build"
)

// Default configures the default target.
var Default = build.BuildAll

// Integration runs live Oracle integration tests (-tags integration) across configured CG_IT_<VER>_* targets.
func Integration() error {
	cmd := exec.Command("go", "test", "-v", "-tags", "integration", "-count=1", "./pkg/...")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
