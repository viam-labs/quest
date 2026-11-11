// Package main is the Quest module's entrypoint.
package main

import (
	"go.viam.com/rdk/components/input"
	"go.viam.com/rdk/components/posetracker"
	"go.viam.com/rdk/module"
	"go.viam.com/rdk/resource"

	questviammodule "github.com/viam-labs/quest"
)

func main() {
	module.ModularMain(
		resource.APIModel{API: posetracker.API, Model: questviammodule.ControllerPoseTrackerModel},
		resource.APIModel{API: input.API, Model: questviammodule.ControllerInputModel},
	)
}
