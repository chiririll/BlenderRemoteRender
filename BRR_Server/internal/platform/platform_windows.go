// SPDX-License-Identifier: GPL-3.0-or-later
package platform

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func LockDataDir(dir string) (*os.File, error) {
	name := filepath.Join(dir, ".brr.lock")
	path, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	// Zero sharing denies other instances access until this handle closes, even after a crash.
	h, err := syscall.CreateFile(path, syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), name), nil
}

// CommandContext already terminates the Blender process on Windows.
func ConfigureCancellation(*exec.Cmd) {}
