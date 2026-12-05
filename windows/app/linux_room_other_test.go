//go:build !windows

package main

import (
	"context"
	"testing"
)

// The room is made inside "Making room for Linux", before root.disk. Off
// Windows the room refuses, so the step must fail rather than skip it.
func TestReplaceWindowsMakesTheRoomInTheRootDiskStep(t *testing.T) {
	steps := productionInstallSteps(context.Background(), InstallConfig{DiskSizeGB: 40, ReplaceWindows: true}, func(ProgressEvent) {})
	for _, step := range steps {
		if step.name != StepInstallerMakingRoomForLinux {
			continue
		}
		if err := step.fn(); err == nil {
			t.Fatal("the root.disk step did not ask for the Linux room")
		}
		return
	}
	t.Fatal("no root.disk step")
}
